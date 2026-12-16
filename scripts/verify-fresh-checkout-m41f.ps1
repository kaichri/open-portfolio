# Reproducible M4.1f Fresh-Checkout Build Verification (K27 / K35 / K44)
# Copies ONLY source files (NO node_modules, NO web/dist, NO data/, NO *.tsbuildinfo) into an isolated temp directory,
# then executes: npm ci -> npm run typecheck -> npm test -> npm run build -> go build (external out path) -> go vet -> go test
# AND builds + starts the hardened non-root Docker image from a second clean copy with NO local web/dist!

$ErrorActionPreference = "Stop"

function Get-FreeLoopbackPort {
    $listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $port = $listener.LocalEndpoint.Port
    $listener.Stop()
    return $port
}

$runSuffix = "$(Get-Date -Format 'yyyyMMddHHmmss')-$(Get-Random -Minimum 1000 -Maximum 9999)"
$freshRoot = Join-Path $env:TEMP "op-fresh-checkout-$runSuffix"
$copyA     = Join-Path $freshRoot "copy-local-build"
$copyB     = Join-Path $freshRoot "copy-docker-build"
$outBin    = Join-Path $freshRoot "openportfolio-fresh.exe"
$imageTag  = "openportfolio:fresh-m41f-$runSuffix"
$ctrName   = "op-fresh-ctr-$runSuffix"
$volName   = "op-fresh-vol-$runSuffix"
$hostPort  = Get-FreeLoopbackPort
$prodToken = "fresh-check-token-$runSuffix"
$freshOwnerHash = '$argon2id$v=19$m=19456,t=1,p=1$hOefkFUnv3a4W8PsRHAT5g$DqySeaVaTF32bKrplhjSTvZZBVcZimSMRouiaVhc40s'
$freshOwnerPassword = "M5-Synthetic-Test-Passphrase-2026!"

$repoRoot = (Resolve-Path ".").Path

function Copy-CleanSource([string]$dst) {
    New-Item -ItemType Directory -Force $dst | Out-Null
    # Export tracked files + untracked non-ignored files using git ls-files (strictly excludes node_modules, web/dist, data/, *.tsbuildinfo!)
    $files = & git ls-files --cached --others --exclude-standard
    if ($LASTEXITCODE -ne 0) { throw "git ls-files failed" }
    foreach ($rel in $files) {
        if ($rel -like "web/dist/*" -or $rel -like "*.tsbuildinfo" -or $rel -like "data/*") { continue }
        $srcFile = Join-Path $repoRoot $rel
        if (Test-Path $srcFile -PathType Leaf) {
            $dstFile = Join-Path $dst $rel
            $dstDir = Split-Path -Parent $dstFile
            if (-not (Test-Path $dstDir)) { New-Item -ItemType Directory -Force $dstDir | Out-Null }
            Copy-Item -Path $srcFile -Destination $dstFile -Force
        }
    }
}

Write-Host "==> Fresh-Checkout Identity: ROOT=$freshRoot IMAGE=$imageTag PORT=$hostPort"

try {
    Write-Host "`n==> [1/4] Exporting TWO clean source trees (zero node_modules, zero web/dist, zero tsbuildinfo)..."
    Copy-CleanSource $copyA
    Copy-CleanSource $copyB
    if (Test-Path (Join-Path $copyA "frontend\node_modules")) { throw "copyA unexpectedly contains node_modules" }
    if (Test-Path (Join-Path $copyA "web\dist\index.html"))   { throw "copyA unexpectedly contains web/dist" }
    if (Test-Path (Join-Path $copyA "frontend\tsconfig.tsbuildinfo")) { throw "K27 FAIL: tsconfig.tsbuildinfo leaked into clean export!" }
    Write-Host "CLEAN_EXPORT_OK=true"

    Write-Host "`n==> [2/4] Copy A: npm ci -> typecheck -> unit tests -> Vite+PWA build..."
    Push-Location (Join-Path $copyA "frontend")
    try {
        npm ci --no-audit --no-fund
        if ($LASTEXITCODE -ne 0) { throw "npm ci failed" }
        npm run typecheck
        if ($LASTEXITCODE -ne 0) { throw "npm run typecheck failed" }
        npm test
        if ($LASTEXITCODE -ne 0) { throw "npm test failed" }
        npm run build
        if ($LASTEXITCODE -ne 0) { throw "npm run build failed" }
    } finally {
        Pop-Location
    }

    Write-Host "`n==> [3/4] Copy A: Go build (external output) + go vet + go test -short..."
    $env:PATH = "$env:LOCALAPPDATA\Programs\Go\bin;$env:PATH"
    Push-Location $copyA
    try {
        go build -o $outBin ./cmd/openportfolio
        if ($LASTEXITCODE -ne 0) { throw "go build failed" }
        if (-not (Test-Path $outBin)) { throw "expected output binary at $outBin" }
        go vet ./...
        if ($LASTEXITCODE -ne 0) { throw "go vet failed" }
        go test -count=1 -short ./...
        if ($LASTEXITCODE -ne 0) { throw "go test failed" }
    } finally {
        Pop-Location
    }
    Write-Host "FRESH_LOCAL_BUILD_AND_TESTS_OK=true"

    Write-Host "`n==> [4/4] Copy B (ZERO local web/dist): Docker build -> Hardened Non-Root Production Start -> Health & 401/200 Check..."
    docker build -t $imageTag $copyB
    if ($LASTEXITCODE -ne 0) { throw "docker build from clean copyB failed" }
    docker volume create $volName | Out-Null
    docker run --rm --user 0:0 -v "${volName}:/d" alpine:3.21 sh -c "chown -R 10001:10001 /d"
    docker run -d --name $ctrName `
        --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m `
        -p "127.0.0.1:${hostPort}:8080" `
        -v "${volName}:/data" `
        -e OPENPORTFOLIO_ENV=production `
        -e OPENPORTFOLIO_AUTH_TOKEN=$prodToken `
        -e "OPENPORTFOLIO_OWNER_PASSWORD_HASH=$freshOwnerHash" `
        -e OPENPORTFOLIO_DB_PATH=/data/openportfolio.sqlite `
        $imageTag serve | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "docker run fresh production container failed" }

    $base = "http://127.0.0.1:$hostPort"
    $health = $null
    for ($i = 0; $i -lt 100; $i++) {
        try {
            $health = Invoke-RestMethod -Uri "$base/healthz" -TimeoutSec 1
            if ($health.status -eq "ok") { break }
        } catch { Start-Sleep -Milliseconds 100 }
    }
    if ($null -eq $health -or $health.status -ne "ok" -or $health.syntheticMode -ne $false) {
        docker logs $ctrName
        throw "Fresh production container health check failed: $($health | ConvertTo-Json -Compress)"
    }
    $unauthStatus = 0
    try { $null = Invoke-WebRequest -Uri "$base/api/v1/summary?scope=all" -UseBasicParsing }
    catch { $unauthStatus = [int]$_.Exception.Response.StatusCode }
    if ($unauthStatus -ne 401) { throw "Expected 401 without token on fresh prod container, got $unauthStatus" }

    $loginBody = @{ username = "owner"; password = $freshOwnerPassword } | ConvertTo-Json -Compress
    $loginResp = Invoke-WebRequest -Method Post -Uri "$base/api/v1/auth/login" -ContentType "application/json" -Body $loginBody -UseBasicParsing
    $setCookie = (($loginResp.Headers["Set-Cookie"] | Select-Object -First 1) -split ";")[0]
    if (-not $setCookie.StartsWith("__Host-openportfolio_session=")) { throw "Fresh production login did not set session cookie" }
    $sum = Invoke-RestMethod -Uri "$base/api/v1/summary?scope=all" -Headers @{ Cookie = $setCookie }
    if ($sum.asOf -ne $health.serverDate) {
        throw "K09 fresh prod check failed: summary.asOf=$($sum.asOf) != health.serverDate=$($health.serverDate)"
    }
    Write-Host "FRESH_DOCKER_PROD_OK healthDate=$($health.serverDate) synthetic=$($health.syntheticMode) unauth=401 authSummaryAsOf=$($sum.asOf)"
    Write-Host "`nALL M4.1f FRESH-CHECKOUT VERIFICATIONS PASSED!"
}
catch {
    Write-Error $_
    exit 1
}
finally {
    $ErrorActionPreference = "Continue"
    if ($ctrName -match '^op-fresh-ctr-')  { & docker rm -f $ctrName 2>&1 | Out-Null }
    if ($volName -match '^op-fresh-vol-')  { & docker volume rm -f $volName 2>&1 | Out-Null }
    if ($imageTag -match '^openportfolio:fresh-m41f-') { & docker rmi -f $imageTag 2>&1 | Out-Null }
    if (Test-Path $freshRoot) { Remove-Item -Recurse -Force -ErrorAction SilentlyContinue $freshRoot }
}
