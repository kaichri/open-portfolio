# Reproducible M4 Docker & Linux verification:
# 1. Linux `go vet` + `CGO_ENABLED=1 go test -race -short` + 20k/10y benchmark with real Poppler `pdftotext -layout`
# 2. Multi-stage hardened non-root Docker image build (`openportfolio:local-m4`)
# 3. Fail-closed production check (refuses start when OPENPORTFOLIO_ENV=production without OPENPORTFOLIO_AUTH_TOKEN)
# 4. Hardened container start (uid 10001, read_only, cap_drop ALL, synthetic seeded M4 portfolio)
# 5. Live SPA + M1-M4 APIs (credit risk/collateral/history/stress/simulate-trade, zero-mutation check, Coinbase isolation & idempotency) + atomic backup/verify + `docker stats`

$ErrorActionPreference = "Stop"

Write-Host "==> Ensuring Docker daemon is reachable..."
$ErrorActionPreference = "Continue"
$null = & docker info --format "{{.ServerVersion}}" 2>&1
$dockerReady = ($LASTEXITCODE -eq 0)
$ErrorActionPreference = "Stop"
if (-not $dockerReady) {
    Write-Host "==> Starting Docker Desktop..."
    docker desktop start --timeout 90
    if ($LASTEXITCODE -ne 0) { throw "Failed to start Docker Desktop" }
}
$dockerVer = docker info --format "{{.ServerVersion}}"
Write-Host "DOCKER_VERSION=$dockerVer"

Write-Host "`n==> [1/5] Running Linux go vet + go test -race (-short) + 20k/10y benchmark with real poppler-utils (pdftotext)..."
$repoPath = (Resolve-Path ".").Path
docker run --rm -v "${repoPath}:/src" -w /src golang:1.25-alpine sh -c "apk add --no-cache gcc musl-dev poppler-utils >/dev/null && pdftotext -v 2>&1 | head -n 1 && go vet ./... && CGO_ENABLED=1 go test -race -short -count=1 ./... && go test -v -count=1 -run TestBenchmark20kBookings10Years ./internal/valuation"
if ($LASTEXITCODE -ne 0) { throw "Linux race/poppler test suite failed" }

Write-Host "`n==> [2/5] Building multi-stage hardened non-root Docker image (openportfolio:local-m4)..."
docker compose build
if ($LASTEXITCODE -ne 0) { throw "docker compose build failed" }

$imgSize = docker images openportfolio:local-m4 --format "{{.Repository}}:{{.Tag}} {{.Size}}"
Write-Host "IMAGE_SIZE=$imgSize"

Write-Host "`n==> [3/5] Verifying fail-closed production startup without OPENPORTFOLIO_AUTH_TOKEN..."
$ErrorActionPreference = "Continue"
$failOut = docker run --rm -e OPENPORTFOLIO_ENV=production -e OPENPORTFOLIO_AUTH_TOKEN= openportfolio:local-m4 serve 2>&1
$failCode = $LASTEXITCODE
$ErrorActionPreference = "Stop"
if ($failCode -eq 0) {
    throw "Production mode unexpectedly started without OPENPORTFOLIO_AUTH_TOKEN!"
}
Write-Host "FAIL_CLOSED_PROD_EXIT=$failCode"

Write-Host "`n==> [4/5] Starting hardened container (non-root 10001, read_only, cap_drop ALL, seeded synthetic M4 on port 18081)..."
$env:OPENPORTFOLIO_ENV = "development"
$env:OPENPORTFOLIO_SEED_SYNTHETIC = "true"
$env:OPENPORTFOLIO_PORT = "18081"
docker compose down -v 2>$null | Out-Null
$swStart = [System.Diagnostics.Stopwatch]::StartNew()
docker compose up -d
if ($LASTEXITCODE -ne 0) { throw "docker compose up failed" }

$base = "http://127.0.0.1:18081"

try {
    $health = $null
    for ($i = 0; $i -lt 100; $i++) {
        try {
            $health = Invoke-RestMethod -Uri "$base/healthz" -TimeoutSec 1
            if ($health.status -eq "ok") { break }
        } catch {
            Start-Sleep -Milliseconds 100
        }
    }
    $swStart.Stop()
    if ($null -eq $health -or $health.status -ne "ok") {
        docker compose logs
        throw "Container did not become healthy in time"
    }
    Write-Host "CONTAINER_READY_MS=$([math]::Round($swStart.Elapsed.TotalMilliseconds, 1))"
    Write-Host "CONTAINER_HEALTH=$($health | ConvertTo-Json -Compress)"

    $cid = docker compose ps -q openportfolio
    $uidOut = docker exec $cid id
    Write-Host "CONTAINER_ID_USER=$uidOut"

    Start-Sleep -Seconds 5
    $idleStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
    Write-Host "CONTAINER_IDLE_STATS=$idleStats"

    Write-Host "`n==> [5/5] Measuring live SPA + M1-M4 APIs, Stress & Trade Simulation, Coinbase Isolation, Latencies & Backup..."
    $spaResp = Invoke-WebRequest -Uri "$base/" -UseBasicParsing
    $swResp = Invoke-WebRequest -Uri "$base/sw.js" -UseBasicParsing
    Write-Host "SPA_STATUS=$($spaResp.StatusCode) LENGTH=$($spaResp.RawContentLength) SW_STATUS=$($swResp.StatusCode)"

    # Verify M4 Credit Risk, Collateral & Coinbase Isolation
    $risk = Invoke-RestMethod -Uri "$base/api/v1/credit/risk?asOf=2026-12-11"
    $col = Invoke-RestMethod -Uri "$base/api/v1/credit/collateral?asOf=2026-12-11"
    $sum = Invoke-RestMethod -Uri "$base/api/v1/summary?scope=all&asOf=2026-12-11"
    Write-Host "M4_RISK_AVAIL=$($risk.calculatedModel.availableCreditEur) REPORTED=$($risk.brokerReported.reportedAvailableEur) DELTA=$($risk.brokerReported.deltaToCalculatedEur) CRIT_DROP=$($risk.calculatedModel.criticalDropPct)"
    Write-Host "M4_COLLATERAL_TOTAL=$($col.totalCollateralValueEur) ELIGIBLE_POS=$($col.eligiblePositions.Count) EXCLUDED_COINBASE=$($col.excludedPositions.Count)"
    if ($risk.calculatedModel.availableCreditEur -ne "30000.00" -or $sum.credit.creditHeadroomEur -ne "30000.00") {
        throw "Mismatch between /credit/risk and /summary available credit!"
    }
    if ($risk.brokerReported.reportedAvailableEur -ne "28500.00" -or $risk.brokerReported.deltaToCalculatedEur -ne "-1500.00") {
        throw "Unexpected broker-reported separation values!"
    }

    # Verify M4 Stress Referenzfall (-25% / -20pp => 0.00) & Read-Only Trade Simulation (zero mutation!)
    $stressRef = Invoke-RestMethod -Method Post -Uri "$base/api/v1/credit/stress" -ContentType "application/json" -Body '{"asOf":"2026-12-11","globalDropPct":"25.00","globalLendingReductionPct":"20.00"}'
    Write-Host "M4_STRESS_REF_AVAIL=$($stressRef.stressed.availableCreditEur) SHORTFALL=$($stressRef.stressed.shortfallEur) STATUS=$($stressRef.stressed.riskStatus)"
    if ($stressRef.stressed.availableCreditEur -ne "0.00" -or $stressRef.stressed.shortfallEur -ne "0.00") {
        throw "Referenzfall stress test did not equal exact 0.00!"
    }

    $acwi = $col.eligiblePositions | Where-Object { $_.isin -eq "IE00B4L5Y983" } | Select-Object -First 1
    $tradeBody = @{
        asOf = "2026-12-11"
        instrumentId = $acwi.instrumentId
        side = "BUY"
        grossAmountEur = "10000.00"
        feeEur = "5.90"
        fundingSource = "CREDIT"
    } | ConvertTo-Json -Compress
    $tradeSim = Invoke-RestMethod -Method Post -Uri "$base/api/v1/credit/simulate-trade" -ContentType "application/json" -Body $tradeBody
    Write-Host "M4_TRADE_SIM_FEASIBLE=$($tradeSim.feasible) AVAIL_AFTER=$($tradeSim.after.availableCreditEur) DELTA=$($tradeSim.deltaAvailableEur)"
    if (-not $tradeSim.feasible -or $tradeSim.after.availableCreditEur -ne "25994.10") {
        throw "Unexpected trade simulation output!"
    }

    # Verify History & Zero-Mutation after stress + trade simulations
    $hist = Invoke-RestMethod -Uri "$base/api/v1/credit/history?from=2025-01-01&to=2026-12-11"
    $riskAfter = Invoke-RestMethod -Uri "$base/api/v1/credit/risk?asOf=2026-12-11"
    Write-Host "M4_HISTORY_POINTS=$($hist.series.Count) ZERO_MUTATION_AVAIL=$($riskAfter.calculatedModel.availableCreditEur)"
    if ($riskAfter.calculatedModel.availableCreditEur -ne "30000.00") {
        throw "Read-only simulations mutated baseline credit state!"
    }

    # Verify M3 Coinbase sync idempotency + strict Flatex collateral invariance
    $sync1 = Invoke-RestMethod -Method Post -Uri "$base/api/v1/integrations/coinbase/sync" -ContentType "application/json" -Body '{"mode":"INCREMENTAL"}'
    $sync2 = Invoke-RestMethod -Method Post -Uri "$base/api/v1/integrations/coinbase/sync" -ContentType "application/json" -Body '{"mode":"INCREMENTAL"}'
    $riskPostSync = Invoke-RestMethod -Uri "$base/api/v1/credit/risk?asOf=2026-12-11"
    Write-Host "COINBASE_SYNC1=imp:$($sync1.run.itemsImported) SYNC2=imp:$($sync2.run.itemsImported) POST_SYNC_COLLATERAL=$($riskPostSync.calculatedModel.totalCollateralValueEur)"
    if ($sync1.run.itemsImported -ne 3 -or $sync2.run.itemsImported -ne 0 -or $riskPostSync.calculatedModel.totalCollateralValueEur -ne "60000.00") {
        throw "Coinbase sync idempotency or Flatex collateral isolation check failed!"
    }

    # Measure 50 calls each on /summary, /credit/risk, /credit/collateral, /credit/stress, /credit/history (p50/p95)
    foreach ($ep in @(
        @{ name = "SUMMARY"; method = "Get"; url = "$base/api/v1/summary?scope=all&asOf=2026-12-11"; body = $null },
        @{ name = "CREDIT_RISK"; method = "Get"; url = "$base/api/v1/credit/risk?asOf=2026-12-11"; body = $null },
        @{ name = "CREDIT_COLLATERAL"; method = "Get"; url = "$base/api/v1/credit/collateral?asOf=2026-12-11"; body = $null },
        @{ name = "CREDIT_STRESS"; method = "Post"; url = "$base/api/v1/credit/stress"; body = '{"asOf":"2026-12-11","globalDropPct":"25.00","globalLendingReductionPct":"20.00"}' },
        @{ name = "CREDIT_HISTORY"; method = "Get"; url = "$base/api/v1/credit/history?from=2025-01-01&to=2026-12-11"; body = $null }
    )) {
        $lat = @()
        for ($i = 0; $i -lt 50; $i++) {
            $sw = [System.Diagnostics.Stopwatch]::StartNew()
            if ($ep.method -eq "Post") {
                $null = Invoke-RestMethod -Method Post -Uri $ep.url -ContentType "application/json" -Body $ep.body
            } else {
                $null = Invoke-RestMethod -Uri $ep.url
            }
            $sw.Stop()
            $lat += $sw.Elapsed.TotalMilliseconds
        }
        $sorted = $lat | Sort-Object
        Write-Host "CONTAINER_API_$($ep.name)_P50_MS=$([math]::Round($sorted[24], 2)) P95_MS=$([math]::Round($sorted[47], 2))"
    }

    # Trigger atomic VACUUM INTO backup & verify via CLI inside container
    $bk = Invoke-RestMethod -Method Post -Uri "$base/api/v1/admin/backups"
    Write-Host "BACKUP_DIR=$($bk.backupDir) INTEGRITY=$($bk.manifest.integrityCheck) FK_ROWS=$($bk.manifest.foreignKeyRows)"

    $verifyOut = docker exec $cid /app/openportfolio verify-backup $bk.backupDir
    if ($LASTEXITCODE -ne 0) { throw "CLI verify-backup failed inside container" }
    Write-Host "CLI_VERIFY_BACKUP_OK=true"

    $loadStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
    Write-Host "CONTAINER_POST_LOAD_STATS=$loadStats"
}
finally {
    Write-Host "`n==> Cleaning up test container and volume..."
    docker compose down -v
}
Write-Host "`nALL M4 DOCKER VERIFICATIONS PASSED!"
