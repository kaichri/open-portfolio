# Isolated M4.1e Docker Backup -> Verify -> Live-Lock -> Offline-Restore -> Production Boot Drill
# Uses ONLY ephemeral per-run container/volume/image names; never touches default openportfolio volumes.

$ErrorActionPreference = "Stop"

function Get-FreeLoopbackPort {
    $listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $port = $listener.LocalEndpoint.Port
    $listener.Stop()
    return $port
}

$runSuffix = "$(Get-Date -Format 'yyyyMMddHHmmss')-$(Get-Random -Minimum 1000 -Maximum 9999)"
$imageTag  = "openportfolio:drill-m41e-$runSuffix"
$srcVol    = "op-drill-m41e-src-$runSuffix"
$dstVol    = "op-drill-m41e-dst-$runSuffix"
$bkVol     = "op-drill-m41e-bk-$runSuffix"
$srcCtr    = "op-drill-m41e-src-ctr-$runSuffix"
$dstCtr    = "op-drill-m41e-dst-ctr-$runSuffix"
$portA     = Get-FreeLoopbackPort
$portB     = Get-FreeLoopbackPort
$prodToken = "synthetic-drill-token-$runSuffix"

Write-Host "==> Isolated M4.1e Drill Identity: IMAGE=$imageTag SRC_VOL=$srcVol DST_VOL=$dstVol BK_VOL=$bkVol"

try {
    Write-Host "`n==> [1/6] Building hardened single-container image ($imageTag)..."
    docker build -t $imageTag .
    if ($LASTEXITCODE -ne 0) { throw "docker build failed" }

    Write-Host "`n==> [2/6] Initializing isolated Docker volumes & non-secret config..."
    docker volume create $srcVol | Out-Null
    docker volume create $dstVol | Out-Null
    docker volume create $bkVol  | Out-Null
    # Pre-create volume ownership for non-root UID 10001 and a non-secret config file inside srcVol
    docker run --rm --user 0:0 -v "${srcVol}:/src" -v "${dstVol}:/dst" -v "${bkVol}:/bk" alpine:3.21 sh -c "mkdir -p /src/config /src/receipts /dst /bk && printf 'timezone=Europe/Vienna\nlocale=de-AT\n' > /src/config/openportfolio.conf && chown -R 10001:10001 /src /dst /bk"
    if ($LASTEXITCODE -ne 0) { throw "volume init failed" }

    Write-Host "`n==> [3/6] Starting hardened Source Container A (port $portA) & ingesting synthetic Flatex PDF..."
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

    # Upload & commit a synthetic CSV receipt via multipart POST /api/v1/imports so an original receipt is persisted in /data/receipts/by-hash/...
    $accounts = Invoke-RestMethod -Uri "$baseA/api/v1/accounts"
    $flxDepot = ($accounts.items | Where-Object { $_.provider -eq "FLATEX" -and $_.accountType -eq "DEPOT" } | Select-Object -First 1).id
    $flxCash  = ($accounts.items | Where-Object { $_.provider -eq "FLATEX" -and $_.accountType -eq "CASH" }  | Select-Object -First 1).id
    if ([string]::IsNullOrWhiteSpace($flxDepot) -or [string]::IsNullOrWhiteSpace($flxCash)) { throw "Could not find Flatex depot/cash accounts" }
    $csvText = "format_marker;external_id;trade_date;value_date;event_type;isin;instrument_name;asset_class;quantity;unit_price;trade_currency;fx_rate_quote_per_eur;gross_amount;fee_amount;tax_amount;net_cash_amount;cash_currency`nPARQET_SYNTHETIC_EXAMPLE_V0;DRILL-M41E-001;2024-06-15;2024-06-17;BUY;IE00B4L5Y983;Amundi MSCI ACWI ETF;ETF;2;120.00;EUR;;240.00;5.90;0.00;-245.90;EUR`n"
    $tmpCsv = Join-Path $env:TEMP "drill-m41e-$runSuffix.csv"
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
    $null = Invoke-RestMethod -Method Post -Uri "$baseA/api/v1/imports/$($batch.id)/commit" -ContentType "application/json" -Headers @{ "Idempotency-Key" = "drill-commit-m41e" } -Body $commitBody

    # Capture exact source financial state & original receipt SHA-256
    $sumA  = Invoke-RestMethod -Uri "$baseA/api/v1/summary?scope=all&asOf=2026-12-11"
    $posA  = Invoke-RestMethod -Uri "$baseA/api/v1/positions?scope=all&asOf=2026-12-11"
    $riskA = Invoke-RestMethod -Uri "$baseA/api/v1/credit/risk?asOf=2026-12-11"
    $srcReceiptList = docker exec $srcCtr sh -c "find /data/receipts -type f | sort | xargs sha256sum"
    $srcCfgHash     = docker exec $srcCtr sha256sum /data/config/openportfolio.conf
    Write-Host "SRC_SUMMARY net=$($sumA.netEur) gross=$($sumA.grossEur) cash=$($sumA.cashEur) invested=$($sumA.investedEur) headroom=$($sumA.credit.creditHeadroomEur)"
    Write-Host "SRC_RECEIPTS=$srcReceiptList"

    Write-Host "`n==> [4/6] Running Online Full Backup (HTTP API), Verify-Backup (HTTP+CLI), AND Live-Lock Rejection check..."
    $bkObj = Invoke-RestMethod -Method Post -Uri "$baseA/api/v1/admin/backups"
    $bundleName = $bkObj.bundleId
    if ([string]::IsNullOrWhiteSpace($bundleName)) { throw "HTTP backup did not return bundleId" }
    Write-Host "BACKUP_CREATED bundle=$bundleName schema=$($bkObj.manifest.schemaVersion) receipts=$($bkObj.manifest.receiptFileCount) configs=$($bkObj.manifest.configFileCount)"

    $verifyReq = @{ bundleId = $bundleName } | ConvertTo-Json -Compress
    $httpVer = Invoke-RestMethod -Method Post -Uri "$baseA/api/v1/admin/backups/verify" -ContentType "application/json" -Body $verifyReq
    if ($httpVer.integrityCheck -ne "ok") { throw "HTTP verify-backup failed" }

    $null = docker exec $srcCtr /app/openportfolio verify-backup "/data/backups/$bundleName"
    if ($LASTEXITCODE -ne 0) { throw "CLI verify-backup failed" }

    # Live-lock test: MUST FAIL while Container A is still running and holding /data/.openportfolio.lock!
    $ErrorActionPreference = "Continue"
    $lockOut = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 --tmpfs /tmp:size=32m -v "${srcVol}:/data" -v "${bkVol}:/backups:ro" $imageTag restore "/backups/$bundleName" /data/openportfolio.sqlite /data/receipts /data/config 2>&1
    $lockExit = $LASTEXITCODE
    $ErrorActionPreference = "Stop"
    if ($lockExit -eq 0) { throw "LIVE-LOCK FAILURE: restore succeeded against an active running server!" }
    Write-Host "LIVE_LOCK_REJECTED_OK exit=$lockExit msg=$($lockOut -join ' ')"

    Write-Host "`n==> [5/6] Stopping Container A & running Offline Restore into BRAND-NEW empty volume B ($dstVol)..."
    docker stop $srcCtr | Out-Null
    $restoreJson = docker run --rm --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 --tmpfs /tmp:size=64m -v "${bkVol}:/backups:ro" -v "${dstVol}:/restore-target" $imageTag restore "/backups/$bundleName" /restore-target/openportfolio.sqlite /restore-target/receipts /restore-target/config
    if ($LASTEXITCODE -ne 0) { throw "Offline restore into empty volume B failed" }
    Write-Host "OFFLINE_RESTORE_OK=$restoreJson"

    Write-Host "`n==> [6/6] Starting hardened Production Container B on Volume B ONLY (no seed, fail-closed auth)..."
    docker run -d --name $dstCtr `
        --read-only --cap-drop=ALL --security-opt=no-new-privileges:true --user 10001:10001 `
        --tmpfs /tmp:size=64m `
        -p "127.0.0.1:${portB}:8080" `
        -v "${dstVol}:/data" `
        -e OPENPORTFOLIO_ENV=production `
        -e OPENPORTFOLIO_SEED_SYNTHETIC=false `
        -e "OPENPORTFOLIO_AUTH_TOKEN=$prodToken" `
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

    # Verify K08: unauthenticated request returns 401
    $unauthStatus = 0
    try {
        $null = Invoke-WebRequest -Uri "$baseB/api/v1/summary?scope=all&asOf=2026-12-11" -UseBasicParsing
    } catch {
        $unauthStatus = [int]$_.Exception.Response.StatusCode
    }
    if ($unauthStatus -ne 401) { throw "Expected 401 without token in prod mode, got $unauthStatus" }

    $authHdr = @{ Authorization = "Bearer $prodToken" }
    $sumB  = Invoke-RestMethod -Uri "$baseB/api/v1/summary?scope=all&asOf=2026-12-11" -Headers $authHdr
    $posB  = Invoke-RestMethod -Uri "$baseB/api/v1/positions?scope=all&asOf=2026-12-11" -Headers $authHdr
    $riskB = Invoke-RestMethod -Uri "$baseB/api/v1/credit/risk?asOf=2026-12-11" -Headers $authHdr
    $dstReceiptList = docker exec $dstCtr sh -c "find /data/receipts -type f | sort | xargs sha256sum"
    $dstCfgHash     = docker exec $dstCtr sha256sum /data/config/openportfolio.conf

    if ($sumA.netEur -ne $sumB.netEur -or $sumA.grossEur -ne $sumB.grossEur -or $sumA.cashEur -ne $sumB.cashEur -or $sumA.investedEur -ne $sumB.investedEur -or $sumA.credit.creditHeadroomEur -ne $sumB.credit.creditHeadroomEur -or [string]::IsNullOrWhiteSpace($sumB.netEur)) {
        throw "Summary mismatch after Docker offline restore! A=$($sumA | ConvertTo-Json -Compress) B=$($sumB | ConvertTo-Json -Compress)"
    }
    if ($riskA.calculatedModel.availableCreditEur -ne $riskB.calculatedModel.availableCreditEur -or $riskA.calculatedModel.totalCollateralValueEur -ne $riskB.calculatedModel.totalCollateralValueEur) {
        throw "Credit risk mismatch after Docker offline restore!"
    }
    if ($posA.items.Count -ne $posB.items.Count -or $posB.items.Count -eq 0) {
        throw "Position count mismatch after Docker offline restore: A=$($posA.items.Count) B=$($posB.items.Count)"
    }
    if ($srcReceiptList -ne $dstReceiptList -or [string]::IsNullOrWhiteSpace($dstReceiptList)) {
        throw "Restored receipt checksums mismatch! A=$srcReceiptList B=$dstReceiptList"
    }
    if ($srcCfgHash -ne $dstCfgHash) {
        throw "Restored config checksum mismatch! A=$srcCfgHash B=$dstCfgHash"
    }

    Write-Host "DRILL_VERIFY_OK unauth=401 net=$($sumB.netEur) gross=$($sumB.grossEur) cash=$($sumB.cashEur) invested=$($sumB.investedEur) headroom=$($sumB.credit.creditHeadroomEur) positions=$($posB.items.Count)"
    Write-Host "DRILL_RECEIPTS_IDENTICAL=$dstReceiptList"
    Write-Host "DRILL_CONFIG_IDENTICAL=$dstCfgHash"
    Write-Host "`nM4.1e ISOLATED DOCKER BACKUP/RESTORE DRILL PASSED!"
}
catch {
    Write-Error $_
    exit 1
}
finally {
    $ErrorActionPreference = "Continue"
    Write-Host "`n==> Cleaning up ONLY isolated M4.1e drill containers, volumes & image..."
    if ($srcCtr -match '^op-drill-m41e-') { & docker rm -f $srcCtr $dstCtr 2>&1 | Out-Null }
    if ($srcVol -match '^op-drill-m41e-') { & docker volume rm -f $srcVol $dstVol $bkVol 2>&1 | Out-Null }
    if ($imageTag -match '^openportfolio:drill-m41e-') { & docker rmi -f $imageTag 2>&1 | Out-Null }
}
