# Reproducible M3 Docker & Linux verification:
# 1. Linux `go vet` + `CGO_ENABLED=1 go test -race -short` + 20k/10y benchmark with real Poppler `pdftotext -layout`
# 2. Multi-stage hardened non-root Docker image build (`openportfolio:local-m3`)
# 3. Fail-closed production check (refuses start when OPENPORTFOLIO_ENV=production without OPENPORTFOLIO_AUTH_TOKEN)
# 4. Hardened container start (uid 10001, read_only, cap_drop ALL, synthetic seeded M3 portfolio)
# 5. Live SPA + M2/M3 APIs (summary, positions, performance, views, coinbase sync + idempotency, migration plan) + atomic backup/verify + `docker stats`

$ErrorActionPreference = "Stop"

$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
$listener.Start()
$hostPort = $listener.LocalEndpoint.Port
$listener.Stop()
$runSuffix = "$(Get-Date -Format 'yyyyMMddHHmmss')-$(Get-Random -Minimum 1000 -Maximum 9999)"
$project = "op-verify-m3-$runSuffix"
$imageTag = "openportfolio:verify-m3-$runSuffix"
$env:OPENPORTFOLIO_IMAGE = $imageTag
$env:OPENPORTFOLIO_PORT = "$hostPort"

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

Write-Host "`n==> [2/5] Building multi-stage hardened non-root Docker image ($imageTag)..."
docker compose -p $project build
if ($LASTEXITCODE -ne 0) { throw "docker compose build failed" }

$imgSize = docker images $imageTag --format "{{.Repository}}:{{.Tag}} {{.Size}}"
Write-Host "IMAGE_SIZE=$imgSize"

Write-Host "`n==> [3/5] Verifying fail-closed production startup without OPENPORTFOLIO_AUTH_TOKEN..."
$ErrorActionPreference = "Continue"
$failOut = docker run --rm -e OPENPORTFOLIO_ENV=production -e OPENPORTFOLIO_AUTH_TOKEN= $imageTag serve 2>&1
$failCode = $LASTEXITCODE
$ErrorActionPreference = "Stop"
if ($failCode -eq 0) {
    throw "Production mode unexpectedly started without OPENPORTFOLIO_AUTH_TOKEN!"
}
Write-Host "FAIL_CLOSED_PROD_EXIT=$failCode"

Write-Host "`n==> [4/5] Starting hardened container (project=$project, non-root 10001, read_only, cap_drop ALL, port=$hostPort)..."
$env:OPENPORTFOLIO_ENV = "development"
$env:OPENPORTFOLIO_SEED_SYNTHETIC = "true"
$env:OPENPORTFOLIO_AUTH_TOKEN = ""
$swStart = [System.Diagnostics.Stopwatch]::StartNew()
docker compose -p $project up -d
if ($LASTEXITCODE -ne 0) { throw "docker compose up failed" }

$base = "http://127.0.0.1:$hostPort"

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
        docker compose -p $project logs
        throw "Container did not become healthy in time"
    }
    Write-Host "CONTAINER_READY_MS=$([math]::Round($swStart.Elapsed.TotalMilliseconds, 1))"
    Write-Host "CONTAINER_HEALTH=$($health | ConvertTo-Json -Compress)"

    $cid = docker compose -p $project ps -q openportfolio
    $uidOut = docker exec $cid id
    Write-Host "CONTAINER_ID_USER=$uidOut"

    Start-Sleep -Seconds 3
    $idleStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
    Write-Host "CONTAINER_IDLE_STATS=$idleStats"

    Write-Host "`n==> [5/5] Measuring live SPA + M2/M3 API latencies + Coinbase Sync & Views + atomic backup/verify..."
    $spaResp = Invoke-WebRequest -Uri "$base/" -UseBasicParsing
    $swResp = Invoke-WebRequest -Uri "$base/sw.js" -UseBasicParsing
    Write-Host "SPA_STATUS=$($spaResp.StatusCode) LENGTH=$($spaResp.RawContentLength) SW_STATUS=$($swResp.StatusCode)"

    # Verify M3 Coinbase sync + idempotency + Flatex collateral invariance inside container
    $sync1 = Invoke-RestMethod -Method Post -Uri "$base/api/v1/integrations/coinbase/sync" -ContentType "application/json" -Body '{"mode":"INCREMENTAL"}'
    $sync2 = Invoke-RestMethod -Method Post -Uri "$base/api/v1/integrations/coinbase/sync" -ContentType "application/json" -Body '{"mode":"INCREMENTAL"}'
    Write-Host "COINBASE_SYNC1=imp:$($sync1.run.itemsImported),pend:$($sync1.run.itemsPending) SYNC2_IDEMPOTENT=imp:$($sync2.run.itemsImported)"
    if ($sync1.run.itemsImported -ne 3 -or $sync2.run.itemsImported -ne 0) {
        throw "Unexpected Coinbase sync idempotency inside container"
    }

    $views = Invoke-RestMethod -Uri "$base/api/v1/views"
    $mig = Invoke-RestMethod -Uri "$base/api/v1/imports/migration/plan"
    Write-Host "SAVED_VIEWS=$($views.items.Count) PARQET_VERIFIED=$($mig.parqetFormatVerified) POLICIES=$($mig.policies.Count)"

    $sum = Invoke-RestMethod -Uri "$base/api/v1/summary?scope=all&asOf=2026-12-11"
    Write-Host "SUMMARY_HEADROOM=$($sum.credit.creditHeadroomEur) ELIGIBLE_COLLATERAL=$($sum.credit.eligibleCollateralEur)"
    if ($sum.credit.creditHeadroomEur -ne "30000.00" -or $sum.credit.eligibleCollateralEur -ne "60000.00") {
        throw "Flatex credit headroom drifted after Coinbase sync!"
    }

    # Measure 50 calls each on /summary, /positions, /performance, /integrations/coinbase (p50/p95)
    foreach ($ep in @(
        @{ name = "SUMMARY"; url = "$base/api/v1/summary?scope=all&asOf=2026-12-11" },
        @{ name = "POSITIONS"; url = "$base/api/v1/positions?scope=all&asOf=2026-12-11" },
        @{ name = "PERFORMANCE"; url = "$base/api/v1/performance?scope=all&from=2026-01-01&to=2026-12-11" },
        @{ name = "COINBASE_STATUS"; url = "$base/api/v1/integrations/coinbase" }
    )) {
        $lat = @()
        for ($i = 0; $i -lt 50; $i++) {
            $sw = [System.Diagnostics.Stopwatch]::StartNew()
            $null = Invoke-RestMethod -Uri $ep.url
            $sw.Stop()
            $lat += $sw.Elapsed.TotalMilliseconds
        }
        $sorted = $lat | Sort-Object
        Write-Host "CONTAINER_API_$($ep.name)_P50_MS=$([math]::Round($sorted[24], 2)) P95_MS=$([math]::Round($sorted[47], 2))"
    }

    # Trigger atomic VACUUM INTO backup & verify via CLI inside container
    $bk = Invoke-RestMethod -Method Post -Uri "$base/api/v1/admin/backups"
    Write-Host "BACKUP_BUNDLE_ID=$($bk.bundleId) INTEGRITY=$($bk.manifest.integrityCheck) FK_ROWS=$($bk.manifest.foreignKeyRows)"

    $verifyOut = docker exec $cid /app/openportfolio verify-backup "/data/backups/$($bk.bundleId)"
    if ($LASTEXITCODE -ne 0) { throw "CLI verify-backup failed inside container" }
    Write-Host "CLI_VERIFY_BACKUP_OK=true"

    $loadStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
    Write-Host "CONTAINER_POST_LOAD_STATS=$loadStats"
}
finally {
    $ErrorActionPreference = "Continue"
    if ($project -match '^op-verify-m3-\d{14}-\d{4}$') {
        Write-Host "`n==> Cleaning up ONLY isolated verification project $project..."
        & docker compose -p $project down -v --remove-orphans 2>&1 | Out-Null
        & docker rmi -f $imageTag 2>&1 | Out-Null
    }
}
Write-Host "`nALL M3 DOCKER VERIFICATIONS PASSED!"
