# Isolated M4.3a Strict-Policy Docker Backup -> Verify -> Live-Lock -> Offline-Restore -> Exception-Plan -> Production Boot Drill (T-23, T-32, T-37)
# Uses ONLY ephemeral per-run container/volume/image names; never touches default openportfolio volumes.

$ErrorActionPreference = "Stop"

function Get-FreeLoopbackPort {
    $listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $port = $listener.LocalEndpoint.Port
    $listener.Stop()
    return $port
}

function Invoke-HttpStatusAndBody {
    param(
        [string]$Method,
        [string]$Uri,
        [hashtable]$Headers = @{}
    )
    $curlArgs = @("-sS", "-X", $Method, "-w", "`n%{http_code}")
    foreach ($k in $Headers.Keys) {
        $curlArgs += @("-H", "${k}: $($Headers[$k])")
    }
    $curlArgs += $Uri
    $raw = & curl.exe @curlArgs
    $lines = @($raw)
    $status = [int]$lines[-1]
    $body = ""
    if ($lines.Count -gt 1) {
        $body = ($lines[0..($lines.Count - 2)] -join "`n")
    }
    return @{ Status = $status; Body = $body }
}

$runSuffix = "$(Get-Date -Format 'yyyyMMddHHmmss')-$(Get-Random -Minimum 1000 -Maximum 9999)"
$imageTag  = "openportfolio:drill-m43a-$runSuffix"
$srcVol    = "op-drill-m43a-src-$runSuffix"
$dstVol    = "op-drill-m43a-dst-$runSuffix"
$bkVol     = "op-drill-m43a-bk-$runSuffix"
$srcCtr    = "op-drill-m43a-src-ctr-$runSuffix"
$srcOptCtr = "op-drill-m43a-src-opt-$runSuffix"
$dstCtr    = "op-drill-m43a-dst-ctr-$runSuffix"
$portA     = Get-FreeLoopbackPort
$portAOpt  = Get-FreeLoopbackPort
$portB     = Get-FreeLoopbackPort
$prodToken = "synthetic-drill-token-$runSuffix"
$prodOwnerHash = '$argon2id$v=19$m=19456,t=1,p=1$hOefkFUnv3a4W8PsRHAT5g$DqySeaVaTF32bKrplhjSTvZZBVcZimSMRouiaVhc40s'
$prodOwnerPassword = "M5-Synthetic-Test-Passphrase-2026!"

Write-Host "==> Isolated M4.3a Drill Identity: IMAGE=$imageTag SRC_VOL=$srcVol DST_VOL=$dstVol BK_VOL=$bkVol"

try {
    Write-Host "`n==> [1/9] Building hardened single-container image ($imageTag)..."
    docker build -t $imageTag .
    if ($LASTEXITCODE -ne 0) { throw "docker build failed" }

    Write-Host "`n==> [2/9] Initializing isolated Docker volumes & non-secret config..."
    docker volume create $srcVol | Out-Null
    docker volume create $dstVol | Out-Null
    docker volume create $bkVol  | Out-Null
    docker run --rm --user 0:0 -v "${srcVol}:/src" -v "${dstVol}:/dst" -v "${bkVol}:/bk" alpine:3.21 sh -c "mkdir -p /src/config /src/receipts /dst /bk && printf 'timezone=Europe/Vienna\nlocale=de-AT\n' > /src/config/openportfolio.conf && chown -R 10001:10001 /src /dst /bk"
    if ($LASTEXITCODE -ne 0) { throw "volume init failed" }

    Write-Host "`n==> [3/9] Verifying invalid OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS=yes exits 1 for BOTH serve & backup (T-23f / T-32)..."
    foreach ($subCmd in @("serve", "backup")) {
        $ErrorActionPreference = "Continue"
        $badOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
            --tmpfs /tmp:size=32m -v "${srcVol}:/data" `
            -e OPENPORTFOLIO_ENV=development `
            -e OPENPORTFOLIO_DB_PATH=/data/openportfolio.sqlite `
            -e OPENPORTFOLIO_BACKUP_DIR=/data/backups `
            -e OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS=yes `
            $imageTag $subCmd 2>&1
        $badExit = $LASTEXITCODE
        $ErrorActionPreference = "Stop"
        if ($badExit -ne 1) { throw "Expected exit 1 for invalid env on '$subCmd', got exit=$badExit out=$($badOut -join ' ')" }
        Write-Host "INVALID_ENV_REJECTED_OK cmd=$subCmd exit=$badExit"
    }

    Write-Host "`n==> [4/9] Starting hardened Source Container A (port $portA, strict default) & ingesting synthetic receipt..."
    docker run -d --name $srcCtr `
        --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m `
        -p "127.0.0.1:${portA}:8080" `
        -v "${srcVol}:/data" -v "${bkVol}:/data/backups" `
        -e OPENPORTFOLIO_ENV=development `
        -e OPENPORTFOLIO_SEED_SYNTHETIC=true `
        -e OPENPORTFOLIO_DB_PATH=/data/openportfolio.sqlite `
        -e OPENPORTFOLIO_BACKUP_DIR=/data/backups `
        -e OPENPORTFOLIO_RECEIPTS_DIR=/data/receipts `
        -e OPENPORTFOLIO_CONFIG_FILES=/data/config/openportfolio.conf `
        $imageTag serve | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "start container A failed" }

    $baseA = "http://127.0.0.1:$portA"
    $ready = $false
    for ($i = 0; $i -lt 100; $i++) {
        try {
            $h = Invoke-RestMethod -Uri "$baseA/healthz" -TimeoutSec 1
            if ($h.status -eq "ok") { $ready = $true; break }
        } catch { Start-Sleep -Milliseconds 100 }
    }
    if (-not $ready) { docker logs $srcCtr; throw "Container A did not become healthy" }

    $accounts = Invoke-RestMethod -Uri "$baseA/api/v1/accounts"
    $flxDepot = ($accounts.items | Where-Object { $_.provider -eq "FLATEX" -and $_.accountType -eq "DEPOT" } | Select-Object -First 1).id
    $flxCash  = ($accounts.items | Where-Object { $_.provider -eq "FLATEX" -and $_.accountType -eq "CASH" }  | Select-Object -First 1).id
    if ([string]::IsNullOrWhiteSpace($flxDepot) -or [string]::IsNullOrWhiteSpace($flxCash)) { throw "Could not find Flatex depot/cash accounts" }
    $csvText = "format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency`nPARQET_SYNTHETIC_EXAMPLE_V0;DRILL-M43A-001;2024-06-15;2024-06-17;BUY;IE00B4L5Y983;Amundi MSCI ACWI ETF;ETF;2;120.00;EUR;;240.00;5.90;0.00;-245.90;EUR`n"
    $tmpCsv = Join-Path $env:TEMP "drill-m43a-$runSuffix.csv"
    [System.IO.File]::WriteAllText($tmpCsv, $csvText, [System.Text.UTF8Encoding]::new($false))
    try {
        $batchJson = & curl.exe -sS -f -X POST "$baseA/api/v1/imports" `
            -F "sourceType=PARQET_HISTORICAL_SYNTHETIC" `
            -F "targetAccountId=$flxDepot" `
            -F "cashAccountId=$flxCash" `
            -F "files=@$tmpCsv;type=text/csv"
        if ($LASTEXITCODE -ne 0) { throw "multipart import preview failed" }
        $batch = $batchJson | ConvertFrom-Json
    } finally {
        Remove-Item -Force -ErrorAction SilentlyContinue $tmpCsv
    }
    $commitBody = @{ expectedVersion = $batch.version } | ConvertTo-Json -Compress
    $null = Invoke-RestMethod -Method Post -Uri "$baseA/api/v1/imports/$($batch.id)/commit" -ContentType "application/json" -Headers @{ "Idempotency-Key" = "drill-commit-m43a" } -Body $commitBody

    # Capture FULL source financial domain state (T-37)
    $sumA  = Invoke-RestMethod -Uri "$baseA/api/v1/summary?scope=all&asOf=2026-12-11"
    $posA  = Invoke-RestMethod -Uri "$baseA/api/v1/positions?scope=all&asOf=2026-12-11"
    $actA  = Invoke-RestMethod -Uri "$baseA/api/v1/activities?limit=500"
    $riskA = Invoke-RestMethod -Uri "$baseA/api/v1/credit/risk?asOf=2026-12-11"
    $colA  = Invoke-RestMethod -Uri "$baseA/api/v1/credit/collateral?asOf=2026-12-11"
    $srcReceiptList = (docker exec $srcCtr sh -c "find /data/receipts -type f | sort | xargs sha256sum") -join "`n"
    $srcCfgHash     = (docker exec $srcCtr sha256sum /data/config/openportfolio.conf) -join "`n"
    Write-Host "SRC_DOMAIN net=$($sumA.netEur) gross=$($sumA.grossEur) cash=$($sumA.cashEur) positions=$($posA.items.Count) activities=$($actA.items.Count) availCredit=$($riskA.calculatedModel.availableCreditEur)"

    Write-Host "`n==> [5/9] Strict Complete Manifest 2.1 Backup (HTTP), :ro Verify (HTTP+CLI pure JSON), & Live-Lock check (T-23a)..."
    $bkObj = Invoke-RestMethod -Method Post -Uri "$baseA/api/v1/admin/backups"
    $bundleName = $bkObj.bundleId
    if ([string]::IsNullOrWhiteSpace($bundleName)) { throw "HTTP backup did not return bundleId" }
    if ($bkObj.manifest.schemaVersion -ne "2.1" -or $bkObj.manifest.bundleComplete -ne $true -or ([int]$bkObj.manifest.missingReceiptCount) -ne 0) {
        throw "Expected strict complete Manifest 2.1 backup, got: $($bkObj.manifest | ConvertTo-Json -Compress)"
    }
    Write-Host "STRICT_BACKUP_OK bundle=$bundleName schema=$($bkObj.manifest.schemaVersion) complete=$($bkObj.manifest.bundleComplete) receipts=$($bkObj.manifest.receiptFileCount) configs=$($bkObj.manifest.configFileCount)"

    $verifyReq = @{ bundleId = $bundleName } | ConvertTo-Json -Compress
    $httpVer = Invoke-RestMethod -Method Post -Uri "$baseA/api/v1/admin/backups/verify" -ContentType "application/json" -Body $verifyReq
    if ($httpVer.integrityCheck -ne "ok" -or $httpVer.schemaVersion -ne "2.1") { throw "HTTP verify-backup failed" }

    # CLI verify-backup on :ro mount -> stdout MUST be 100% pure JSON (N-21, T-32)!
    $cliVerOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -e OPENPORTFOLIO_VERIFY_SCRATCH_DIR=/tmp `
        $imageTag verify-backup "/backups/$bundleName"
    if ($LASTEXITCODE -ne 0) { throw "CLI :ro verify-backup failed" }
    $cliVerJson = ($cliVerOut -join "`n") | ConvertFrom-Json
    if ($cliVerJson.schemaVersion -ne "2.1" -or $cliVerJson.bundleComplete -ne $true) { throw "CLI :ro verify JSON mismatch" }
    Write-Host "CLI_RO_VERIFY_JSON_OK schema=$($cliVerJson.schemaVersion) complete=$($cliVerJson.bundleComplete)"

    # Live-lock test: MUST FAIL with TARGET_IN_USE while Container A is still running (T-32)!
    $ErrorActionPreference = "Continue"
    $lockOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=32m -v "${srcVol}:/data" -v "${bkVol}:/backups:ro" `
        $imageTag restore "/backups/$bundleName" /data/openportfolio.sqlite /data/receipts /data/config 2>&1
    $lockExit = $LASTEXITCODE
    $ErrorActionPreference = "Stop"
    $lockText = ($lockOut -join " ")
    if ($lockExit -ne 1 -or $lockText -notmatch "TARGET_IN_USE") { throw "LIVE-LOCK FAILURE: expected exit=1 TARGET_IN_USE, got exit=$lockExit out=$lockText" }
    Write-Host "LIVE_LOCK_REJECTED_OK exit=$lockExit code=TARGET_IN_USE"

    Write-Host "`n==> [6/9] Dry-Run Exit 0 on empty Volume B + Offline Restore + Production Boot + Full Financial Domain Parity (T-23a / T-32 / T-37)..."
    $dryFreshOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/restore-target" `
        $imageTag restore --dry-run "/backups/$bundleName" /restore-target/openportfolio.sqlite /restore-target/receipts /restore-target/config
    if ($LASTEXITCODE -ne 0) { throw "Expected --dry-run exit 0 on fresh empty volume B, got $LASTEXITCODE" }
    $dryFreshPlan = ($dryFreshOut -join "`n") | ConvertFrom-Json
    if ($dryFreshPlan.restoreAllowed -ne $true -or [string]::IsNullOrWhiteSpace($dryFreshPlan.planDigest)) { throw "Fresh dry-run plan unexpected" }
    Write-Host "DRY_RUN_FRESH_OK exit=0 digest=$($dryFreshPlan.planDigest)"
    $restoreOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/restore-target" `
        $imageTag restore "/backups/$bundleName" /restore-target/openportfolio.sqlite /restore-target/receipts /restore-target/config
    if ($LASTEXITCODE -ne 0) { throw "Offline restore into empty volume B failed" }
    $restoreJson = ($restoreOut -join "`n") | ConvertFrom-Json
    if ($restoreJson.cleanupPending -ne $false) { throw "Expected cleanupPending=false on clean fresh restore, got $($restoreJson.cleanupPending)" }
    Write-Host "OFFLINE_RESTORE_JSON_OK schema=$($restoreJson.manifest.schemaVersion) cleanupPending=$($restoreJson.cleanupPending)"

    docker run -d --name $dstCtr `
        --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m `
        -p "127.0.0.1:${portB}:8080" `
        -v "${dstVol}:/data" `
        -e OPENPORTFOLIO_ENV=production `
        -e OPENPORTFOLIO_SEED_SYNTHETIC=false `
        -e "OPENPORTFOLIO_AUTH_TOKEN=$prodToken" `
        -e "OPENPORTFOLIO_OWNER_PASSWORD_HASH=$prodOwnerHash" `
        -e OPENPORTFOLIO_DB_PATH=/data/openportfolio.sqlite `
        -e OPENPORTFOLIO_RECEIPTS_DIR=/data/receipts `
        $imageTag serve | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "start container B failed" }

    $baseB = "http://127.0.0.1:$portB"
    $readyB = $false
    for ($i = 0; $i -lt 100; $i++) {
        try {
            $h = Invoke-RestMethod -Uri "$baseB/healthz" -TimeoutSec 1
            if ($h.status -eq "ok") { $readyB = $true; break }
        } catch { Start-Sleep -Milliseconds 100 }
    }
    if (-not $readyB) { docker logs $dstCtr; throw "Container B did not become healthy" }

    $unauth = Invoke-HttpStatusAndBody -Method "GET" -Uri "$baseB/api/v1/summary?scope=all&asOf=2026-12-11"
    if ($unauth.Status -ne 401) { throw "Expected 401 without token in prod mode, got $($unauth.Status)" }

    $loginBody = @{ username = "owner"; password = $prodOwnerPassword } | ConvertTo-Json -Compress
    $loginResp = Invoke-WebRequest -Method Post -Uri "$baseB/api/v1/auth/login" -ContentType "application/json" -Body $loginBody -UseBasicParsing
    $setCookieB = (($loginResp.Headers["Set-Cookie"] | Select-Object -First 1) -split ";")[0]
    if (-not $setCookieB.StartsWith("__Host-openportfolio_session=")) { throw "Production login did not set session cookie" }
    $authHdr = @{ Cookie = $setCookieB }
    $sumB  = Invoke-RestMethod -Uri "$baseB/api/v1/summary?scope=all&asOf=2026-12-11" -Headers $authHdr
    $posB  = Invoke-RestMethod -Uri "$baseB/api/v1/positions?scope=all&asOf=2026-12-11" -Headers $authHdr
    $actB  = Invoke-RestMethod -Uri "$baseB/api/v1/activities?limit=500" -Headers $authHdr
    $riskB = Invoke-RestMethod -Uri "$baseB/api/v1/credit/risk?asOf=2026-12-11" -Headers $authHdr
    $colB  = Invoke-RestMethod -Uri "$baseB/api/v1/credit/collateral?asOf=2026-12-11" -Headers $authHdr
    $dstReceiptList = (docker exec $dstCtr sh -c "find /data/receipts -type f | sort | xargs sha256sum") -join "`n"
    $dstCfgHash     = (docker exec $dstCtr sha256sum /data/config/openportfolio.conf) -join "`n"

    # Full T-37 canonical comparison across summary, positions, activities, credit risk, collateral, receipts, config!
    if (($sumA | ConvertTo-Json -Depth 10 -Compress) -ne ($sumB | ConvertTo-Json -Depth 10 -Compress)) { throw "Summary mismatch after restore!" }
    if (($posA.items | ConvertTo-Json -Depth 10 -Compress) -ne ($posB.items | ConvertTo-Json -Depth 10 -Compress)) { throw "Positions/FIFO mismatch after restore!" }
    if (($actA.items | ConvertTo-Json -Depth 10 -Compress) -ne ($actB.items | ConvertTo-Json -Depth 10 -Compress)) { throw "Ledger activities mismatch after restore!" }
    if (($riskA.calculatedModel | ConvertTo-Json -Depth 10 -Compress) -ne ($riskB.calculatedModel | ConvertTo-Json -Depth 10 -Compress)) { throw "Credit risk mismatch after restore!" }
    if (($colA.eligiblePositions | ConvertTo-Json -Depth 10 -Compress) -ne ($colB.eligiblePositions | ConvertTo-Json -Depth 10 -Compress)) { throw "Collateral positions mismatch after restore!" }
    if ($srcReceiptList -ne $dstReceiptList -or [string]::IsNullOrWhiteSpace($dstReceiptList)) { throw "Restored receipt checksums mismatch!" }
    if ($srcCfgHash -ne $dstCfgHash) { throw "Restored config checksum mismatch!" }
    Write-Host "FULL_DOMAIN_PARITY_OK unauth=401 activities=$($actB.items.Count) positions=$($posB.items.Count) receipts_match=true config_match=true"

    Write-Host "`n==> [7/9] Missing-Original Injection -> Strict 422, Query 422 Matrix, & HTTP 403 Precedence (T-23b/c / T-32)..."
    # Delete 1 original receipt on Container A so strict backup MUST reject with 422 MISSING_ORIGINAL_RECEIPT!
    $removedFile = (docker exec $srcCtr sh -c "f=`$(find /data/receipts/by-hash -type f | sort | head -n 1); rm -f `"`$f`"; echo `"`$f`"") -join ""
    Write-Host "INJECTED_MISSING_ORIGINAL=$removedFile"
    $bkCountBefore = (docker exec $srcCtr sh -c "ls -1A /data/backups | wc -l").Trim()

    $r422Strict = Invoke-HttpStatusAndBody -Method "POST" -Uri "$baseA/api/v1/admin/backups"
    if ($r422Strict.Status -ne 422 -or $r422Strict.Body -notmatch "MISSING_ORIGINAL_RECEIPT") {
        throw "Expected 422 MISSING_ORIGINAL_RECEIPT, got status=$($r422Strict.Status) body=$($r422Strict.Body)"
    }
    foreach ($q in @("requireAllReceipts=", "requireAllReceipts=yes", "requireAllReceipts=true&requireAllReceipts=false", "allowIncompleteReceipts=true")) {
        $rQ = Invoke-HttpStatusAndBody -Method "POST" -Uri "$baseA/api/v1/admin/backups?$q"
        if ($rQ.Status -ne 422) { throw "Query '$q' expected 422, got $($rQ.Status) body=$($rQ.Body)" }
    }
    # 403 MUST take precedence over missing original!
    $r403 = Invoke-HttpStatusAndBody -Method "POST" -Uri "$baseA/api/v1/admin/backups?requireAllReceipts=false"
    if ($r403.Status -ne 403 -or $r403.Body -notmatch "BACKUP_POLICY_STRICT_ENFORCED") {
        throw "Expected 403 BACKUP_POLICY_STRICT_ENFORCED, got status=$($r403.Status) body=$($r403.Body)"
    }
    $bkCountAfter = (docker exec $srcCtr sh -c "ls -1A /data/backups | wc -l").Trim()
    if ($bkCountBefore -ne $bkCountAfter) { throw "422/403 leaked backup/staging entries! before=$bkCountBefore after=$bkCountAfter" }
    Write-Host "STRICT_HTTP_POLICY_OK 422_missing=true 422_matrix=true 403_precedence=true leaked_entries=0"

    Write-Host "`n==> [8/9] Explicit Opt-Out (OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS=false) & :ro Verify of Incomplete 2.1 Bundle (T-23d / T-32)..."
    docker stop $srcCtr | Out-Null
    docker run -d --name $srcOptCtr `
        --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m `
        -p "127.0.0.1:${portAOpt}:8080" `
        -v "${srcVol}:/data" -v "${bkVol}:/data/backups" `
        -e OPENPORTFOLIO_ENV=development `
        -e OPENPORTFOLIO_SEED_SYNTHETIC=false `
        -e OPENPORTFOLIO_DB_PATH=/data/openportfolio.sqlite `
        -e OPENPORTFOLIO_BACKUP_DIR=/data/backups `
        -e OPENPORTFOLIO_RECEIPTS_DIR=/data/receipts `
        -e OPENPORTFOLIO_CONFIG_FILES=/data/config/openportfolio.conf `
        -e OPENPORTFOLIO_BACKUP_REQUIRE_ALL_RECEIPTS=false `
        $imageTag serve | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "start opt-out container failed" }

    $baseAOpt = "http://127.0.0.1:$portAOpt"
    $readyOpt = $false
    for ($i = 0; $i -lt 100; $i++) {
        try {
            $h = Invoke-RestMethod -Uri "$baseAOpt/healthz" -TimeoutSec 1
            if ($h.status -eq "ok") { $readyOpt = $true; break }
        } catch { Start-Sleep -Milliseconds 100 }
    }
    if (-not $readyOpt) { docker logs $srcOptCtr; throw "Opt-out container did not become healthy" }

    $incObj = Invoke-RestMethod -Method Post -Uri "$baseAOpt/api/v1/admin/backups"
    $incBundle = $incObj.bundleId
    if ($incObj.manifest.schemaVersion -ne "2.1" -or $incObj.manifest.bundleComplete -ne $false -or $incObj.manifest.missingReceiptCount -lt 1) {
        throw "Expected incomplete 2.1 bundle, got: $($incObj.manifest | ConvertTo-Json -Compress)"
    }
    docker stop $srcOptCtr | Out-Null

    $incVerOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -e OPENPORTFOLIO_VERIFY_SCRATCH_DIR=/tmp `
        $imageTag verify-backup "/backups/$incBundle"
    if ($LASTEXITCODE -ne 0) { throw "CLI :ro verify of incomplete 2.1 bundle failed" }
    $incVerJson = ($incVerOut -join "`n") | ConvertFrom-Json
    if ($incVerJson.bundleComplete -ne $false) { throw "Expected bundleComplete=false from verify-backup" }
    Write-Host "OPT_OUT_INCOMPLETE_BACKUP_OK bundle=$incBundle missing=$($incObj.manifest.missingReceiptCount)"

    Write-Host "`n==> [9/9] Restore Target Protection (Bypass A & B, Replaced Receipts & Config), --dry-run Exit 3, Wrong/Stale Digest, & Authorized --confirm-plan Restore (T-23e / T-32)..."
    docker stop $dstCtr | Out-Null
    # Plant (1) extra target-only config (Removed), (2) modified openportfolio.conf (Replaced Config),
    # (3) modified existing receipt file (Replaced Receipt), and (4) extra target-only receipt (Bypass A on complete bundle)!
    docker run --rm --user 10001:10001 -v "${dstVol}:/dst" alpine:3.21 sh -c "printf 'extra=true\n' > /dst/config/target-only.conf && printf 'timezone=Europe/Vienna\nmodified=true\n' > /dst/config/openportfolio.conf && f=`$(find /dst/receipts/by-hash -type f | sort | tail -n 1) && printf 'TAMPERED_TARGET_RECEIPT\n' > `"`$f`" && mkdir -p /dst/receipts/by-hash/ff && printf 'TARGET_ONLY_RECEIPT\n' > /dst/receipts/by-hash/ff/ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
    if ($LASTEXITCODE -ne 0) { throw "plant target diffs failed" }

    # 9a-BypassA: Complete bundle over target superset + replaced receipt/config MUST be blocked (exit=3 on dry-run)!
    $ErrorActionPreference = "Continue"
    $bypassAOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/target" `
        $imageTag restore --dry-run "/backups/$bundleName" /target/openportfolio.sqlite /target/receipts /target/config
    $bypassAExit = $LASTEXITCODE
    $ErrorActionPreference = "Stop"
    if ($bypassAExit -ne 3) { throw "Bypass A complete bundle dry-run expected exit 3, got $bypassAExit" }
    $planA = ($bypassAOut -join "`n") | ConvertFrom-Json
    if ($planA.receiptsDiff.removed.Count -lt 1 -or $planA.receiptsDiff.replaced.Count -lt 1 -or $planA.configDiff.removed.Count -lt 1 -or $planA.configDiff.replaced.Count -lt 1) {
        throw "Bypass A plan missing expected Removed/Replaced diffs: $($planA | ConvertTo-Json -Depth 6 -Compress)"
    }
    Write-Host "BYPASS_A_REPLACED_DIFFS_OK exit=3 recRem=$($planA.receiptsDiff.removed.Count) recRep=$($planA.receiptsDiff.replaced.Count) cfgRem=$($planA.configDiff.removed.Count) cfgRep=$($planA.configDiff.replaced.Count)"

    # 9a. Default restore of incomplete bundle over existing Volume B MUST FAIL with RESTORE_BLOCKED_CONFIRMATION_REQUIRED!
    $ErrorActionPreference = "Continue"
    $defOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/target" `
        $imageTag restore "/backups/$incBundle" /target/openportfolio.sqlite /target/receipts /target/config 2>&1
    $defExit = $LASTEXITCODE
    $ErrorActionPreference = "Stop"
    if ($defExit -ne 1 -or ($defOut -join " ") -notmatch "RESTORE_BLOCKED_CONFIRMATION_REQUIRED") { throw "Default restore expected exit 1 RESTORE_BLOCKED_CONFIRMATION_REQUIRED, got exit=$defExit out=$($defOut -join ' ')" }
    Write-Host "DEFAULT_RESTORE_BLOCKED_OK exit=$defExit code=RESTORE_BLOCKED_CONFIRMATION_REQUIRED"

    # 9b. --dry-run MUST exit 3 with pure JSON plan reporting ALL 6 blockers (incomplete, missing-original match, rec removed/replaced, cfg removed/replaced)!
    $ErrorActionPreference = "Continue"
    $dryOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/target" `
        $imageTag restore --dry-run "/backups/$incBundle" /target/openportfolio.sqlite /target/receipts /target/config
    $dryExit = $LASTEXITCODE
    $ErrorActionPreference = "Stop"
    if ($dryExit -ne 3) { throw "Expected --dry-run exit 3 when blocked, got $dryExit out=$($dryOut -join ' ')" }
    $plan = ($dryOut -join "`n") | ConvertFrom-Json
    if ($plan.restoreAllowed -ne $false -or [string]::IsNullOrWhiteSpace($plan.planDigest) -or $plan.targetOriginalsMatchingMissingDocs.Count -lt 1 -or $plan.receiptsDiff.replaced.Count -lt 1 -or $plan.configDiff.removed.Count -lt 1 -or $plan.configDiff.replaced.Count -lt 1) {
        throw "Dry-run plan missing expected blockers/diffs: $($plan | ConvertTo-Json -Depth 6 -Compress)"
    }
    Write-Host "DRY_RUN_PLAN_OK exit=3 digest=$($plan.planDigest) blockers=$($plan.blockingReasons -join ',')"

    # 9c. Wrong digest AND stale digest (planA.planDigest) MUST fail with RESTORE_PLAN_DIGEST_MISMATCH!
    foreach ($badDig in @(("0" * 64), $planA.planDigest)) {
        $ErrorActionPreference = "Continue"
        $badDigOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
            --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/target" `
            $imageTag restore --confirm-plan $badDig --allow-incomplete-bundle --allow-remove-target-receipts --allow-replace-target-receipts --allow-remove-target-config --allow-replace-target-config `
            "/backups/$incBundle" /target/openportfolio.sqlite /target/receipts /target/config 2>&1
        $badDigExit = $LASTEXITCODE
        $ErrorActionPreference = "Stop"
        if ($badDigExit -ne 1 -or ($badDigOut -join " ") -notmatch "RESTORE_PLAN_DIGEST_MISMATCH") { throw "Bad/stale digest expected exit 1 RESTORE_PLAN_DIGEST_MISMATCH, got exit=$badDigExit out=$($badDigOut -join ' ')" }
    }
    Write-Host "STALE_AND_WRONG_DIGEST_REJECTED_OK exit=1 code=RESTORE_PLAN_DIGEST_MISMATCH"

    # 9d. Bypass B: --allow-incomplete-bundle WITHOUT --allow-remove-target-receipts / --allow-replace-target-receipts MUST fail with RESTORE_BLOCKED_CONFIRMATION_REQUIRED!
    $ErrorActionPreference = "Continue"
    $bypassBOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/target" `
        $imageTag restore --confirm-plan $plan.planDigest --allow-incomplete-bundle --allow-remove-target-config --allow-replace-target-config `
        "/backups/$incBundle" /target/openportfolio.sqlite /target/receipts /target/config 2>&1
    $bypassBExit = $LASTEXITCODE
    $ErrorActionPreference = "Stop"
    if ($bypassBExit -ne 1 -or ($bypassBOut -join " ") -notmatch "RESTORE_BLOCKED_CONFIRMATION_REQUIRED") { throw "Bypass B expected exit 1 RESTORE_BLOCKED_CONFIRMATION_REQUIRED, got exit=$bypassBExit out=$($bypassBOut -join ' ')" }
    Write-Host "BYPASS_B_REJECTED_OK exit=$bypassBExit code=RESTORE_BLOCKED_CONFIRMATION_REQUIRED"

    # 9e. Fully authorized restore with exact planDigest + all 5 required flags MUST SUCCEED cleanly!
    $authRestOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/target" `
        $imageTag restore --confirm-plan $plan.planDigest --allow-incomplete-bundle --allow-remove-target-receipts --allow-replace-target-receipts --allow-remove-target-config --allow-replace-target-config `
        "/backups/$incBundle" /target/openportfolio.sqlite /target/receipts /target/config
    if ($LASTEXITCODE -ne 0) { throw "Authorized exception restore failed" }
    $authRestJson = ($authRestOut -join "`n") | ConvertFrom-Json
    if ($authRestJson.cleanupPending -ne $false) { throw "Expected cleanupPending=false on clean authorized restore, got $($authRestJson.cleanupPending)" }
    # Verify homogeneous target: target-only.conf MUST be gone and openportfolio.conf MUST match original source hash!
    $leftoverCfg = (docker run --rm --user 10001:10001 -v "${dstVol}:/dst" alpine:3.21 sh -c "ls -1 /dst/config" ) -join ","
    $restoredCfgHash = (docker run --rm --user 10001:10001 -v "${dstVol}:/dst" alpine:3.21 sha256sum /dst/config/openportfolio.conf) -join ""
    if ($leftoverCfg -match "target-only.conf") { throw "Homogeneous generation violated: target-only.conf still exists!" }
    if ($restoredCfgHash.Split(' ')[0] -ne $srcCfgHash.Split(' ')[0]) { throw "Replaced config did not restore original source config hash!" }
    Write-Host "AUTHORIZED_EXCEPTION_RESTORE_OK bundleComplete=$($authRestJson.manifest.bundleComplete) cleanupPending=$($authRestJson.cleanupPending) remainingConfig=$leftoverCfg"

    # 9f. T-32 CleanupPending end-to-end Docker proof: plant a DONE-only COMMITTED TX dir with chmod 0500
    #     so recover-restore verifies active DB cleanly, fails only to unlink 02-done.json -> exit 0 + cleanupPending=true,
    #     then after chmod 0700 retries cleanly -> exit 0 + cleanupPending=false + 0 TX residues!
    $txOpId = "0123456789abcdef0123456789abcdef"
    $markerRaw = docker run --rm --user 10001:10001 -v "${dstVol}:/target" alpine:3.21 cat /target/.openportfolio.installation.json
    if ($LASTEXITCODE -ne 0) { throw "read restored installation marker for Step 9f failed" }
    $restoredMarker = ($markerRaw -join "`n") | ConvertFrom-Json
    $targetInstallId = [string]$restoredMarker.installId
    if ([string]::IsNullOrWhiteSpace($targetInstallId)) { throw "restored installation marker missing installId for Step 9f" }
    $doneObj = @{
        schemaVersion        = 3
        opId                 = $txOpId
        state                = "DONE"
        outcome              = "COMMITTED"
        preExistingDbCorrupt = $false
        layout               = @{
            dbFile      = "openportfolio.sqlite"
            receiptsDir = "receipts"
            configDir   = "config"
        }
        prevInstallId        = $targetInstallId
        installId            = $targetInstallId
        expectActiveDb       = $true
        activeEvidence       = @{
            dbSha256            = $authRestJson.manifest.databaseSha256
            minLedgerEventCount = [int]$authRestJson.manifest.ledgerEventCount
            minInputRevision    = [int]$authRestJson.manifest.inputRevision
            migrationCount      = [int]$authRestJson.manifest.migrationCount
            maxMigrationVersion = [int]$authRestJson.manifest.maxMigrationVersion
            expectReceiptsDir   = ($authRestJson.manifest.receiptFileCount -gt 0)
            receiptFiles        = $authRestJson.manifest.receiptFiles
            expectConfigDir     = ($authRestJson.manifest.configFileCount -gt 0)
            configFiles         = $authRestJson.manifest.configFiles
            configFileCount     = [int]$authRestJson.manifest.configFileCount
        }
        completedAtUtc       = "2026-12-16T00:00:00Z"
    }
    $doneJsonStr = $doneObj | ConvertTo-Json -Depth 10 -Compress
    $doneB64 = [Convert]::ToBase64String([System.Text.Encoding]::UTF8.GetBytes($doneJsonStr))
    docker run --rm --user 10001:10001 -v "${dstVol}:/target" alpine:3.21 sh -c "mkdir -p /target/.restore-tx-$txOpId && echo '$doneB64' | base64 -d > /target/.restore-tx-$txOpId/02-done.json && chmod 0500 /target/.restore-tx-$txOpId"
    if ($LASTEXITCODE -ne 0) { throw "plant read-only DONE TX for CleanupPending proof failed" }

    $cpPendingOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${dstVol}:/target" `
        $imageTag recover-restore /target
    if ($LASTEXITCODE -ne 0) { throw "CleanupPending recover-restore expected exit 0 (non-blocking), got $LASTEXITCODE" }
    $cpPendingJson = ($cpPendingOut -join "`n") | ConvertFrom-Json
    if ($cpPendingJson.action -ne "FINALIZED_COMMIT" -or $cpPendingJson.cleanupPending -ne $true -or [string]::IsNullOrWhiteSpace($cpPendingJson.cleanupWarning)) {
        throw "Expected FINALIZED_COMMIT with cleanupPending=true & warning, got: $($cpPendingJson | ConvertTo-Json -Compress)"
    }
    Write-Host "CLEANUP_PENDING_TRUE_OK action=$($cpPendingJson.action) cleanupPending=$($cpPendingJson.cleanupPending)"

    docker run --rm --user 10001:10001 -v "${dstVol}:/target" alpine:3.21 sh -c "chmod 0700 /target/.restore-tx-$txOpId"
    if ($LASTEXITCODE -ne 0) { throw "chmod 0700 TX dir failed" }

    $cpClearOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m -v "${dstVol}:/target" `
        $imageTag recover-restore /target
    if ($LASTEXITCODE -ne 0) { throw "CleanupPending retry recover-restore failed with exit $LASTEXITCODE" }
    $cpClearJson = ($cpClearOut -join "`n") | ConvertFrom-Json
    if ($cpClearJson.action -ne "FINALIZED_COMMIT" -or $cpClearJson.cleanupPending -ne $false) {
        throw "Expected FINALIZED_COMMIT with cleanupPending=false on retry, got: $($cpClearJson | ConvertTo-Json -Compress)"
    }
    $remTxCount = (docker run --rm --user 10001:10001 -v "${dstVol}:/target" alpine:3.21 sh -c "ls -1d /target/.restore-tx-* 2>/dev/null | wc -l").Trim()
    if ($remTxCount -ne "0") { throw "Expected 0 remaining .restore-tx-* dirs after retry, got $remTxCount" }
    Write-Host "CLEANUP_PENDING_RETRY_CLEARED_OK action=$($cpClearJson.action) cleanupPending=$($cpClearJson.cleanupPending) remainingTx=0"

    Write-Host "`nM4.3a EXTENDED STRICT-POLICY DOCKER BACKUP/RESTORE DRILL (T-23 / T-32 / T-37) PASSED!"
}
catch {
    Write-Error $_
    exit 1
}
finally {
    $ErrorActionPreference = "Continue"
    Write-Host "`n==> Cleaning up ONLY isolated M4.3a drill containers, volumes & image..."
    if ($srcCtr -match '^op-drill-m43a-') { & docker rm -f $srcCtr $srcOptCtr $dstCtr 2>&1 | Out-Null }
    if ($srcVol -match '^op-drill-m43a-') { & docker volume rm -f $srcVol $dstVol $bkVol 2>&1 | Out-Null }
    if ($imageTag -match '^openportfolio:drill-m43a-') { & docker rmi -f $imageTag 2>&1 | Out-Null }
}
