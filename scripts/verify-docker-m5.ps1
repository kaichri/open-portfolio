# Isolated M5 production-profile Docker verification (synthetic data only):
# 1. Builds docker-compose.prod.yml with OCI labels, verifies fail-closed production startup
# 2. Starts hardened production container (non-root 10001, read_only, cap_drop ALL, loopback-only port, no docker socket)
# 3. Verifies browser auth: cookie flags, generic errors, CSRF, rotation, restart invalidation, logout, rate limit
# 4. Verifies technical backup token scoping, scheduled backup command (docker exec wget), backup verify
# 5. Runs a production-config restore drill with synthetic data into a fresh volume and compares domain state
# 6. Measures idle/post-load RAM/CPU/PIDs and cleans up ONLY its own ephemeral project resources

$ErrorActionPreference = "Stop"

function Get-FreeLoopbackPort {
    $listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $port = $listener.LocalEndpoint.Port
    $listener.Stop()
    return $port
}

function Invoke-Curl {
    param(
        [string]$Method = "GET",
        [string]$Url,
        [string[]]$Headers = @(),
        [string]$Body = $null,
        [string]$ContentType = $null
    )
    $curlArgs = @("-sS", "-X", $Method, "-D", $script:tmpHdr, "-o", $script:tmpBody, "-w", "%{http_code}")
    foreach ($h in $Headers) { $curlArgs += @("-H", $h) }
    if ($ContentType) { $curlArgs += @("-H", "Content-Type: $ContentType") }
    if (-not [string]::IsNullOrEmpty($Body)) {
        [System.IO.File]::WriteAllText($script:tmpReq, $Body, [System.Text.UTF8Encoding]::new($false))
        $curlArgs += @("--data-binary", "@$($script:tmpReq -replace '\\','/')")
    }
    $curlArgs += $Url
    $statusText = & curl.exe @curlArgs
    if ($LASTEXITCODE -ne 0) { throw "curl failed for $Method $Url" }
    $rawHeaders = [System.IO.File]::ReadAllText($script:tmpHdr)
    $rawBody = [System.IO.File]::ReadAllText($script:tmpBody)
    return @{ Status = [int]$statusText; Headers = $rawHeaders; Body = $rawBody }
}

function Get-HeaderValue {
    param([string]$RawHeaders, [string]$Name)
    $pattern = "(?im)^" + [regex]::Escape($Name) + ":\s*(.+?)\r?$"
    $m = [regex]::Match($RawHeaders, $pattern)
    if ($m.Success) { return $m.Groups[1].Value.Trim() }
    return ""
}

function Get-SetCookieLine {
    param([string]$RawHeaders)
    $pattern = "(?im)^Set-Cookie:\s*(.+?)\r?$"
    $m = [regex]::Match($RawHeaders, $pattern)
    if ($m.Success) { return $m.Groups[1].Value.Trim() }
    return ""
}

function Invoke-Login {
    param([string]$Base, [string]$User, [string]$Password, [string]$CookiePair = "")
    $headers = @()
    if ($CookiePair) { $headers += "Cookie: $CookiePair" }
    $payload = (@{ username = $User; password = $Password } | ConvertTo-Json -Compress)
    return Invoke-Curl -Method "POST" -Url "$Base/api/v1/auth/login" -Headers $headers -Body $payload -ContentType "application/json"
}

function Wait-Health {
    param([string]$Base, [int]$Attempts = 120)
    for ($i = 0; $i -lt $Attempts; $i++) {
        try {
            $resp = Invoke-Curl -Method "GET" -Url "$Base/healthz"
            if ($resp.Status -eq 200 -and $resp.Body -match '"status"\s*:\s*"ok"') { return ($resp.Body | ConvertFrom-Json) }
        } catch {
            # retry until ready
        }
        Start-Sleep -Milliseconds 100
    }
    return $null
}

function Write-EnvFile {
    param([string]$Path, [string]$BackupToken)
    $lines = @(
        "OPENPORTFOLIO_AUTH_TOKEN=$BackupToken"
    )
    [System.IO.File]::WriteAllLines($Path, $lines, [System.Text.UTF8Encoding]::new($false))
}

function Write-OwnerHashFile {
    param([string]$Path, [string]$OwnerHash)
    [System.IO.File]::WriteAllText($Path, $OwnerHash.Trim() + "`n", [System.Text.UTF8Encoding]::new($false))
}

$repoPath = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$runSuffix = "$(Get-Date -Format 'yyyyMMddHHmmss')-$(Get-Random -Minimum 1000 -Maximum 9999)"
$project = "op-verify-m5-$runSuffix"
$imageTag = "openportfolio:m5-$runSuffix"
$restoreCtr = "op-verify-m5-restored-$runSuffix"
$dstVol = "op-verify-m5-dst-$runSuffix"
$hostPort = Get-FreeLoopbackPort
$restorePort = Get-FreeLoopbackPort
$ownerUser = "owner"
$ownerPassword = "M5-Docker-Synthetic-Passphrase-2026!"
$placeholderHash = '$argon2id$v=19$m=19456,t=1,p=1$hOefkFUnv3a4W8PsRHAT5g$DqySeaVaTF32bKrplhjSTvZZBVcZimSMRouiaVhc40s'
$backupToken = "m5-backup-token-" + [guid]::NewGuid().ToString("N") + [guid]::NewGuid().ToString("N")
$tmpDir = Join-Path $env:TEMP "op-verify-m5-$runSuffix"
New-Item -ItemType Directory -Path $tmpDir -Force | Out-Null
$script:tmpHdr = Join-Path $tmpDir "headers.txt"
$script:tmpBody = Join-Path $tmpDir "body.txt"
$script:tmpReq = Join-Path $tmpDir "reqbody.txt"
$envFile = Join-Path $tmpDir "openportfolio.env"
$ownerHashFile = Join-Path $tmpDir "openportfolio_owner_password_hash"
$composeEnvFile = Join-Path $tmpDir "compose.env"

function Invoke-TestCompose {
    & docker compose --env-file $composeEnvFile -f (Join-Path $repoPath "docker-compose.prod.yml") -p $project @args
}

Write-Host "==> Isolated M5 verification identity: PROJECT=$project IMAGE=$imageTag PORT=$hostPort RESTORE_PORT=$restorePort"

$composeValues = @{
    OPENPORTFOLIO_IMAGE = $imageTag
    OPENPORTFOLIO_ENV_FILE = $envFile
    OPENPORTFOLIO_OWNER_PASSWORD_HASH_FILE = $ownerHashFile
    OPENPORTFOLIO_LOOPBACK_PORT = "$hostPort"
    OPENPORTFOLIO_VERSION = "v0.1.0-verify"
    OPENPORTFOLIO_REVISION = (git -C $repoPath rev-parse --short HEAD)
    OPENPORTFOLIO_DATA_VOLUME = "$project-data"
    OPENPORTFOLIO_BACKUP_VOLUME = "$project-backups"
}
$previousValues = @{}

try {
    foreach ($key in $composeValues.Keys) {
        $previousValues[$key] = [Environment]::GetEnvironmentVariable($key)
        [Environment]::SetEnvironmentVariable($key, $null)
    }
    $composeLines = foreach ($key in $composeValues.Keys) { "$key='$($composeValues[$key])'" }
    [System.IO.File]::WriteAllLines($composeEnvFile, $composeLines, [System.Text.UTF8Encoding]::new($false))
    Push-Location $repoPath
    try {
        Write-Host "`n==> [1/9] Building production-profile image with OCI labels..."
        # Compose reads the runtime-env file during config and build.
        Write-EnvFile -Path $envFile -BackupToken $backupToken

        Invoke-TestCompose build
        if ($LASTEXITCODE -ne 0) { throw "production compose build failed" }
        Invoke-TestCompose config --quiet
        if ($LASTEXITCODE -ne 0) { throw "production compose config validation failed" }
        $imgSize = docker images $imageTag --format "{{.Repository}}:{{.Tag}} {{.Size}}"
        Write-Host "IMAGE_SIZE=$imgSize"

        Write-Host "`n==> [2/9] Verifying fail-closed production startup and hash-password CLI..."
        $ErrorActionPreference = "Continue"
        $null = docker run --rm $imageTag serve 2>&1
        $failMissingOwner = $LASTEXITCODE
        $null = docker run --rm -e "OPENPORTFOLIO_OWNER_PASSWORD_HASH=$placeholderHash" -e OPENPORTFOLIO_SEED_SYNTHETIC=true $imageTag serve 2>&1
        $failProdSeed = $LASTEXITCODE
        $null = docker run --rm -e "OPENPORTFOLIO_OWNER_PASSWORD_HASH=$placeholderHash" -e OPENPORTFOLIO_COOKIE_SECURE=false $imageTag serve 2>&1
        $failInsecureCookie = $LASTEXITCODE
        $null = docker run --rm -e "OPENPORTFOLIO_OWNER_PASSWORD_HASH=$placeholderHash" -e OPENPORTFOLIO_AUTH_TOKEN=short $imageTag serve 2>&1
        $failShortToken = $LASTEXITCODE
        $ErrorActionPreference = "Stop"
        if ($failMissingOwner -eq 0 -or $failProdSeed -eq 0 -or $failInsecureCookie -eq 0 -or $failShortToken -eq 0) {
            throw "Fail-closed checks failed: missingOwner=$failMissingOwner prodSeed=$failProdSeed insecureCookie=$failInsecureCookie shortToken=$failShortToken"
        }
        Write-Host "FAIL_CLOSED_OK missingOwner=$failMissingOwner prodSeed=$failProdSeed insecureCookie=$failInsecureCookie shortToken=$failShortToken"

        $hashOut = ($ownerPassword | docker run --rm -i $imageTag hash-password 2>&1 | Out-String)
        $ownerHash = ($hashOut -split "`n" | Where-Object { $_ -match '^\$argon2id\$v=19\$' } | Select-Object -First 1)
        if ([string]::IsNullOrWhiteSpace($ownerHash)) { throw "hash-password CLI did not return an Argon2id PHC string" }
        $ownerHash = $ownerHash.Trim()
        Write-OwnerHashFile -Path $ownerHashFile -OwnerHash $ownerHash

        Write-Host "`n==> [3/9] Starting isolated hardened production container (loopback 127.0.0.1:$hostPort)..."
        $swStart = [System.Diagnostics.Stopwatch]::StartNew()
        Invoke-TestCompose up -d --no-build
        if ($LASTEXITCODE -ne 0) { throw "production compose up failed" }
        $base = "http://127.0.0.1:$hostPort"
        $health = Wait-Health -Base $base
        $swStart.Stop()
        if ($null -eq $health) { Invoke-TestCompose logs; throw "production container did not become healthy" }
        if ($health.syntheticMode -ne $false) { throw "production container must not report syntheticMode=true" }
        Write-Host "CONTAINER_READY_MS=$([math]::Round($swStart.Elapsed.TotalMilliseconds, 1)) HEALTH=$($health | ConvertTo-Json -Compress)"

        $cid = (Invoke-TestCompose ps -q openportfolio).Trim()
        if ([string]::IsNullOrWhiteSpace($cid)) { throw "container id not found" }
        $inspect = (docker inspect $cid | ConvertFrom-Json)[0]
        if ($inspect.Config.User -ne "10001:10001") { throw "unexpected container user: $($inspect.Config.User)" }
        if (-not $inspect.HostConfig.ReadonlyRootfs) { throw "container root filesystem is not read-only" }
        if ($inspect.HostConfig.Privileged) { throw "container must not be privileged" }
        if (-not ($inspect.HostConfig.CapDrop -contains "ALL")) { throw "cap_drop ALL missing" }
        if (-not ($inspect.HostConfig.SecurityOpt -contains "no-new-privileges:true")) { throw "no-new-privileges missing" }
        $mountDestinations = @($inspect.Mounts | ForEach-Object { $_.Destination })
        foreach ($dest in $mountDestinations) {
            if ($dest -ne "/data" -and $dest -ne "/backups" -and $dest -ne "/run/secrets/openportfolio_owner_password_hash") { throw "unexpected mount destination: $dest" }
        }
        if (($inspect.HostConfig.PortBindings.'8080/tcp' | Select-Object -First 1).HostIp -ne "127.0.0.1") { throw "internal port must bind only to 127.0.0.1" }
        $imageVersionLabel = $inspect.Config.Labels.'org.opencontainers.image.version'
        $imageRevisionLabel = $inspect.Config.Labels.'org.opencontainers.image.revision'
        if ($imageVersionLabel -ne "v0.1.0-verify" -or [string]::IsNullOrWhiteSpace($imageRevisionLabel)) { throw "OCI image labels missing/incorrect" }
        Write-Host "HARDENING_OK user=10001:10001 read_only=true cap_drop=ALL no_new_privileges=true mounts=$($mountDestinations -join ',') version=$imageVersionLabel revision=$imageRevisionLabel"

        Start-Sleep -Seconds 5
        $idleStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
        Write-Host "CONTAINER_IDLE_STATS=$idleStats"

        Write-Host "`n==> [4/9] Verifying public endpoints, headers, auth gate and proxy-header trust boundary..."
        $spaResp = Invoke-Curl -Method "GET" -Url "$base/"
        $spaCsp = Get-HeaderValue -RawHeaders $spaResp.Headers -Name "Content-Security-Policy"
        if ($spaResp.Status -ne 200 -or $spaCsp -notmatch "default-src 'self'" -or $spaCsp -match "unsafe-eval") { throw "SPA headers/CSP invalid" }
        $swResp = Invoke-Curl -Method "GET" -Url "$base/sw.js"
        if ($swResp.Status -ne 200 -or $swResp.Body -match "NetworkFirst|CacheFirst|StaleWhileRevalidate") { throw "Service Worker must not runtime-cache API/private data" }
        $healthNoHsts = Invoke-Curl -Method "GET" -Url "$base/healthz" -Headers @("X-Forwarded-Proto: https")
        if ((Get-HeaderValue -RawHeaders $healthNoHsts.Headers -Name "Strict-Transport-Security") -ne "") { throw "untrusted X-Forwarded-Proto must not set HSTS" }
        $unauth = Invoke-Curl -Method "GET" -Url "$base/api/v1/summary?scope=all"
        if ($unauth.Status -ne 401) { throw "unauthenticated API request expected 401, got $($unauth.Status)" }
        if ((Get-HeaderValue -RawHeaders $unauth.Headers -Name "Cache-Control") -ne "no-store") { throw "API Cache-Control must be no-store" }
        $cors = Invoke-Curl -Method "GET" -Url "$base/api/v1/auth/session" -Headers @("Origin: https://evil.example")
        if ((Get-HeaderValue -RawHeaders $cors.Headers -Name "Access-Control-Allow-Origin") -ne "") { throw "restrictive CORS violated" }
        $swCheck = $cors.Status
        Write-Host "PUBLIC_ENDPOINTS_OK spa=200 csp=true sw=200 runtimeCaching=none unauth=401 noCORS=$swCheck"

        Write-Host "`n==> [5/9] Verifying login, generic errors, cookie security, CSRF, session rotation and synthetic data..."
        $wrongLogin = Invoke-Login -Base $base -User $ownerUser -Password "wrong-password-123"
        if ($wrongLogin.Status -ne 401 -or $wrongLogin.Body -notmatch "INVALID_CREDENTIALS" -or $wrongLogin.Body -match "wrong-password") {
            throw "wrong password must return a generic 401 without a session cookie"
        }
        if ((Get-SetCookieLine $wrongLogin.Headers) -ne "") { throw "failed login must not set a session cookie" }

        $login = Invoke-Login -Base $base -User $ownerUser -Password $ownerPassword
        if ($login.Status -ne 200) { throw "login failed: $($login.Status) $($login.Body)" }
        $setCookie = Get-SetCookieLine $login.Headers
        if ($setCookie -notmatch "^__Host-openportfolio_session=" -or $setCookie -notmatch "(?i)HttpOnly" -or $setCookie -notmatch "(?i)Secure" -or $setCookie -notmatch "(?i)SameSite=Strict" -or $setCookie -notmatch "(?i)Path=/") {
            throw "production cookie attributes invalid"
        }
        $cookiePair = ($setCookie -split ";")[0]
        $authJson = $login.Body | ConvertFrom-Json
        $csrf = $authJson.csrfToken
        if (-not $authJson.authenticated -or [string]::IsNullOrWhiteSpace($csrf)) { throw "login response missing auth/csrf" }
        Write-Host "COOKIE_SECURITY_OK name=__Host-openportfolio_session HttpOnly=true Secure=true SameSite=Strict"

        $sum = Invoke-Curl -Method "GET" -Url "$base/api/v1/summary?scope=all&asOf=2026-12-15" -Headers @("Cookie: $cookiePair")
        if ($sum.Status -ne 200) { throw "authenticated summary expected 200, got $($sum.Status)" }

        $noCsrf = Invoke-Curl -Method "POST" -Url "$base/api/v1/portfolios" -Headers @("Cookie: $cookiePair") -Body '{"name":"Synthetic No CSRF"}' -ContentType "application/json"
        if ($noCsrf.Status -ne 403 -or $noCsrf.Body -notmatch "CSRF_INVALID") { throw "POST without CSRF expected 403, got $($noCsrf.Status)" }
        $badCsrf = Invoke-Curl -Method "POST" -Url "$base/api/v1/portfolios" -Headers @("Cookie: $cookiePair", "X-CSRF-Token: wrong") -Body '{"name":"Synthetic Bad CSRF"}' -ContentType "application/json"
        if ($badCsrf.Status -ne 403 -or $badCsrf.Body -notmatch "CSRF_INVALID") { throw "POST with wrong CSRF expected 403, got $($badCsrf.Status)" }

        $authHeaders = @("Cookie: $cookiePair", "X-CSRF-Token: $csrf")
        $acctResp = Invoke-Curl -Method "POST" -Url "$base/api/v1/accounts" -Headers $authHeaders -Body '{"name":"Synthetic M5 Cash","provider":"FLATEX","accountType":"CASH","currency":"EUR","collateralEligible":false}' -ContentType "application/json"
        if ($acctResp.Status -ne 201) { throw "create synthetic account failed: $($acctResp.Status) $($acctResp.Body)" }
        $acct = $acctResp.Body | ConvertFrom-Json
        $depositBody = '{"eventType":"DEPOSIT","tradeDate":"2026-12-01","bookingDate":"2026-12-01","primaryAccountId":"' + $acct.id + '","sourceType":"MANUAL","legs":[{"accountId":"' + $acct.id + '","legRole":"CASH","amount":"1234.56","currency":"EUR"}]}'
        $depResp = Invoke-Curl -Method "POST" -Url "$base/api/v1/activities" -Headers ($authHeaders + @("Idempotency-Key: m5-verify-deposit")) -Body $depositBody -ContentType "application/json"
        if ($depResp.Status -ne 201) { throw "create synthetic deposit failed: $($depResp.Status) $($depResp.Body)" }
        $portfolioBody = '{"name":"Synthetic M5 Portfolio","baseCurrency":"EUR","accountIds":["' + $acct.id + '"]}'
        $portResp = Invoke-Curl -Method "POST" -Url "$base/api/v1/portfolios" -Headers $authHeaders -Body $portfolioBody -ContentType "application/json"
        if ($portResp.Status -ne 201) { throw "create synthetic portfolio failed: $($portResp.Status) $($portResp.Body)" }
        $sumBefore = Invoke-Curl -Method "GET" -Url "$base/api/v1/summary?scope=all&asOf=2026-12-15" -Headers @("Cookie: $cookiePair")
        if ($sumBefore.Status -ne 200) { throw "summary with synthetic data failed" }
        $sumBeforeJson = $sumBefore.Body | ConvertFrom-Json
        Write-Host "AUTH_CSRF_RESOURCE_OK account=$($acct.id) deposit=201 portfolio=201 netEur=$($sumBeforeJson.netEur)"

        $rotate = Invoke-Login -Base $base -User $ownerUser -Password $ownerPassword -CookiePair $cookiePair
        if ($rotate.Status -ne 200) { throw "rotating login failed: $($rotate.Status)" }
        $rotateCookiePair = ((Get-SetCookieLine $rotate.Headers) -split ";")[0]
        $rotateCsrf = ($rotate.Body | ConvertFrom-Json).csrfToken
        if ($rotateCookiePair -eq $cookiePair -or $rotateCsrf -eq $csrf) { throw "session rotation must issue fresh token and csrf" }
        $oldCookieAfterRotate = Invoke-Curl -Method "GET" -Url "$base/api/v1/summary?scope=all" -Headers @("Cookie: $cookiePair")
        if ($oldCookieAfterRotate.Status -ne 401) { throw "rotated old session must be invalidated" }
        $newCookieAfterRotate = Invoke-Curl -Method "GET" -Url "$base/api/v1/summary?scope=all" -Headers @("Cookie: $rotateCookiePair")
        if ($newCookieAfterRotate.Status -ne 200) { throw "rotated new session must be valid" }
        Write-Host "SESSION_ROTATION_OK old=401 new=200"

        Write-Host "`n==> [6/9] Restarting container to verify data persistence and session invalidation..."
        Invoke-TestCompose restart openportfolio
        if ($LASTEXITCODE -ne 0) { throw "container restart failed" }
        $healthAfterRestart = Wait-Health -Base $base
        if ($null -eq $healthAfterRestart) { throw "container unhealthy after restart" }
        $staleAfterRestart = Invoke-Curl -Method "GET" -Url "$base/api/v1/accounts" -Headers @("Cookie: $rotateCookiePair")
        if ($staleAfterRestart.Status -ne 401) { throw "restart must invalidate the previous session" }
        $loginAfterRestart = Invoke-Login -Base $base -User $ownerUser -Password $ownerPassword
        if ($loginAfterRestart.Status -ne 200) { throw "login after restart failed" }
        $cookieAfterRestart = ((Get-SetCookieLine $loginAfterRestart.Headers) -split ";")[0]
        $csrfAfterRestart = ($loginAfterRestart.Body | ConvertFrom-Json).csrfToken
        $acctsAfterRestart = Invoke-Curl -Method "GET" -Url "$base/api/v1/accounts" -Headers @("Cookie: $cookieAfterRestart")
        if ($acctsAfterRestart.Status -ne 200 -or $acctsAfterRestart.Body -notmatch "Synthetic M5 Cash") { throw "synthetic account did not persist across restart" }
        $sumAfterRestart = Invoke-Curl -Method "GET" -Url "$base/api/v1/summary?scope=all&asOf=2026-12-15" -Headers @("Cookie: $cookieAfterRestart")
        $sumAfterRestartJson = $sumAfterRestart.Body | ConvertFrom-Json
        if ($sumAfterRestart.Status -ne 200 -or $sumAfterRestartJson.netEur -ne $sumBeforeJson.netEur) { throw "restart changed synthetic summary" }
        Write-Host "RESTART_OK previousSession=401 account=persisted netEur=$($sumAfterRestartJson.netEur)"

        Write-Host "`n==> [7/9] Verifying scoped backup token, scheduled backup command and backup verify..."
        $scoped = Invoke-Curl -Method "GET" -Url "$base/api/v1/summary?scope=all" -Headers @("Authorization: Bearer $backupToken")
        if ($scoped.Status -ne 403 -or $scoped.Body -notmatch "TECHNICAL_TOKEN_SCOPE_FORBIDDEN") { throw "backup token must be scoped away from financial APIs, got $($scoped.Status)" }
        $wgetCmd = 'wget -qO- --header=Authorization:\ Bearer\ $OPENPORTFOLIO_AUTH_TOKEN --post-data={} http://127.0.0.1:8080/api/v1/admin/backups'
        $wgetOut = (docker exec $cid sh -c $wgetCmd 2>&1 | Out-String)
        if ($LASTEXITCODE -ne 0) { throw "scheduled backup command (docker exec wget) failed: $wgetOut" }
        $backupJson = $wgetOut | ConvertFrom-Json
        $bundleId = $backupJson.bundleId
        if ([string]::IsNullOrWhiteSpace($bundleId)) { throw "scheduled backup returned no bundleId: $wgetOut" }
        $verifyPayload = (@{ bundleId = $bundleId } | ConvertTo-Json -Compress)
        $verifyResp = Invoke-Curl -Method "POST" -Url "$base/api/v1/admin/backups/verify" -Headers @("Authorization: Bearer $backupToken") -Body $verifyPayload -ContentType "application/json"
        if ($verifyResp.Status -ne 200 -or $verifyResp.Body -notmatch '"integrityCheck":\s*"ok"') { throw "backup verify failed: $($verifyResp.Status) $($verifyResp.Body)" }
        Write-Host "BACKUP_OK bundle=$bundleId tokenScope=403 verify=200"

        $logoutNoCsrf = Invoke-Curl -Method "POST" -Url "$base/api/v1/auth/logout" -Headers @("Cookie: $cookieAfterRestart")
        if ($logoutNoCsrf.Status -ne 403) { throw "logout without CSRF expected 403, got $($logoutNoCsrf.Status)" }
        $logout = Invoke-Curl -Method "POST" -Url "$base/api/v1/auth/logout" -Headers @("Cookie: $cookieAfterRestart", "X-CSRF-Token: $csrfAfterRestart")
        if ($logout.Status -ne 204) { throw "logout expected 204, got $($logout.Status)" }
        if ((Get-SetCookieLine $logout.Headers) -notmatch "(?i)Max-Age=0|(?i)Max-Age=-1|(?i)Expires=Thu, 01 Jan 1970") { throw "logout must clear cookie" }
        $afterLogout = Invoke-Curl -Method "GET" -Url "$base/api/v1/summary?scope=all" -Headers @("Cookie: $cookieAfterRestart")
        if ($afterLogout.Status -ne 401) { throw "revoked session expected 401, got $($afterLogout.Status)" }
        Write-Host "LOGOUT_OK logout=204 cleared=true revoked=401"

        Write-Host "`n==> [8/9] Offline restore drill into fresh volume + production boot with synthetic data parity..."
        $bkVol = ($inspect.Mounts | Where-Object { $_.Destination -eq "/backups" } | Select-Object -First 1).Name
        if ([string]::IsNullOrWhiteSpace($bkVol)) { throw "backup volume not found" }
        docker volume create $dstVol | Out-Null
        docker run --rm --user 0:0 -v "${dstVol}:/data" alpine:3.21 sh -c "chown -R 10001:10001 /data" | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "restore target volume init failed" }
        $restoreOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/data" $imageTag restore --scratch-dir /tmp "/backups/$bundleId" /data/openportfolio.sqlite /data/receipts /data/config
        if ($LASTEXITCODE -ne 0) { throw "offline restore failed: $($restoreOut -join ' ')" }
        $restoreJson = ($restoreOut -join "`n") | ConvertFrom-Json
        if ($restoreJson.cleanupPending -ne $false) { throw "unexpected cleanupPending after restore" }

        docker run -d --name $restoreCtr --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 --tmpfs /tmp:size=64m -p "127.0.0.1:${restorePort}:8080" -v "${dstVol}:/data" --env-file $envFile -e OPENPORTFOLIO_ENV=production -e "OPENPORTFOLIO_OWNER_PASSWORD_HASH=$ownerHash" -e OPENPORTFOLIO_LISTEN_ADDR=:8080 -e OPENPORTFOLIO_DB_PATH=/data/openportfolio.sqlite -e OPENPORTFOLIO_RECEIPTS_DIR=/data/receipts -e OPENPORTFOLIO_CONFIG_DIR=/data/config $imageTag serve | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "start restored container failed" }
        $baseB = "http://127.0.0.1:$restorePort"
        $healthB = Wait-Health -Base $baseB
        if ($null -eq $healthB) { throw "restored container did not become healthy" }
        $oldCookieAfterRestore = Invoke-Curl -Method "GET" -Url "$baseB/api/v1/summary?scope=all" -Headers @("Cookie: $cookieAfterRestart")
        if ($oldCookieAfterRestore.Status -ne 401) { throw "the backup must not revive the logged-out session" }
        $loginB = Invoke-Login -Base $baseB -User $ownerUser -Password $ownerPassword
        if ($loginB.Status -ne 200) { throw "login on restored container failed: $($loginB.Status)" }
        $cookieB = ((Get-SetCookieLine $loginB.Headers) -split ";")[0]
        $acctsB = Invoke-Curl -Method "GET" -Url "$baseB/api/v1/accounts" -Headers @("Cookie: $cookieB")
        $actB = Invoke-Curl -Method "GET" -Url "$baseB/api/v1/activities?limit=50" -Headers @("Cookie: $cookieB")
        $portsB = Invoke-Curl -Method "GET" -Url "$baseB/api/v1/portfolios" -Headers @("Cookie: $cookieB")
        $sumB = Invoke-Curl -Method "GET" -Url "$baseB/api/v1/summary?scope=all&asOf=2026-12-15" -Headers @("Cookie: $cookieB")
        if ($acctsB.Status -ne 200 -or $acctsB.Body -notmatch "Synthetic M5 Cash") { throw "restored account missing" }
        if ($actB.Status -ne 200 -or $actB.Body -notmatch "1234.56") { throw "restored deposit activity missing" }
        if ($portsB.Status -ne 200 -or $portsB.Body -notmatch "Synthetic M5 Portfolio") { throw "restored portfolio missing" }
        $sumBJson = $sumB.Body | ConvertFrom-Json
        if ($sumB.Status -ne 200 -or $sumBJson.netEur -ne $sumBeforeJson.netEur) { throw "restored summary netEur mismatch: $($sumBJson.netEur) vs $($sumBeforeJson.netEur)" }
        Write-Host "RESTORE_PARITY_OK oldCookie=401 accounts=ok activities=ok portfolios=ok netEur=$($sumBJson.netEur)"
        docker stop $restoreCtr | Out-Null

        Write-Host "`n==> [9/9] Verifying rate limit and final resource usage..."
        for ($i = 1; $i -le 5; $i++) {
            $fail = Invoke-Login -Base $base -User $ownerUser -Password "wrong-rate-limit-$i"
            if ($fail.Status -ne 401) { throw "rate-limit failure $i expected 401, got $($fail.Status)" }
        }
        $limited = Invoke-Login -Base $base -User $ownerUser -Password $ownerPassword
        if ($limited.Status -ne 429 -or (Get-HeaderValue -RawHeaders $limited.Headers -Name "Retry-After") -eq "") { throw "6th login attempt expected 429 with Retry-After, got $($limited.Status)" }
        Write-Host "RATE_LIMIT_OK rateLimit=429"

        $cid = (Invoke-TestCompose ps -q openportfolio).Trim()
        $loadStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
        Write-Host "CONTAINER_POST_LOAD_STATS=$loadStats"
    } finally {
        Pop-Location
    }
} finally {
    $ErrorActionPreference = "Continue"
    if ($restoreCtr -match '^op-verify-m5-restored-\d{14}-\d{4}$') { & docker rm -f $restoreCtr 2>&1 | Out-Null }
    if ($dstVol -match '^op-verify-m5-dst-\d{14}-\d{4}$') { & docker volume rm -f $dstVol 2>&1 | Out-Null }
    if ($project -match '^op-verify-m5-\d{14}-\d{4}$') {
        Write-Host "`n==> Cleaning up ONLY isolated verification project $project and image $imageTag..."
        Push-Location $repoPath
        try {
            Invoke-TestCompose down -v --remove-orphans 2>&1 | Out-Null
        } finally {
            Pop-Location
        }
        & docker rmi -f $imageTag 2>&1 | Out-Null
    } else {
        Write-Warning "Refusing cleanup: unexpected project name '$project'"
    }
    foreach ($key in $previousValues.Keys) {
        [Environment]::SetEnvironmentVariable($key, $previousValues[$key])
    }
    Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $tmpDir
}
Write-Host "`nALL M5 ISOLATED DOCKER VERIFICATIONS PASSED!"
