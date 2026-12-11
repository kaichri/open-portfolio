# Reproducible M2 Docker & Linux verification:
# 1. Linux `go vet` + `CGO_ENABLED=1 go test -race` with real Poppler `pdftotext -layout` (incl. 20k/10y benchmark)
# 2. Multi-stage hardened non-root Docker image build (Node 22 Vite PWA -> Go 1.25 go:embed -> Alpine 3.21 non-root)
# 3. Fail-closed production check (refuses start when OPENPORTFOLIO_ENV=production without OPENPORTFOLIO_AUTH_TOKEN)
# 4. Hardened container start (uid 10001, read_only, cap_drop ALL, synthetic seeded M2 portfolio)
# 5. Live SPA + M2 Valuation API p50/p95 latencies + atomic backup/CLI verify-backup + idle & post-load `docker stats`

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

Write-Host "`n==> [2/5] Building multi-stage hardened non-root Docker image (openportfolio:local-m2)..."
docker compose build
if ($LASTEXITCODE -ne 0) { throw "docker compose build failed" }

$imgSize = docker images openportfolio:local-m2 --format "{{.Repository}}:{{.Tag}} {{.Size}}"
Write-Host "IMAGE_SIZE=$imgSize"

Write-Host "`n==> [3/5] Verifying fail-closed production startup without OPENPORTFOLIO_AUTH_TOKEN..."
$ErrorActionPreference = "Continue"
$failOut = docker run --rm -e OPENPORTFOLIO_ENV=production -e OPENPORTFOLIO_AUTH_TOKEN= openportfolio:local-m2 serve 2>&1
$failCode = $LASTEXITCODE
$ErrorActionPreference = "Stop"
if ($failCode -eq 0) {
    throw "Production mode unexpectedly started without OPENPORTFOLIO_AUTH_TOKEN!"
}
Write-Host "FAIL_CLOSED_PROD_EXIT=$failCode"

Write-Host "`n==> [4/5] Starting hardened container (non-root 10001, read_only, cap_drop ALL, seeded synthetic M2)..."
$env:OPENPORTFOLIO_ENV = "development"
$env:OPENPORTFOLIO_SEED_SYNTHETIC = "true"
docker compose down -v 2>$null | Out-Null
$swStart = [System.Diagnostics.Stopwatch]::StartNew()
docker compose up -d
if ($LASTEXITCODE -ne 0) { throw "docker compose up failed" }

try {
    $health = $null
    for ($i = 0; $i -lt 100; $i++) {
        try {
            $health = Invoke-RestMethod -Uri "http://127.0.0.1:8080/healthz" -TimeoutSec 1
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

    # Wait briefly for steady-state idle measurement
    Start-Sleep -Seconds 3
    $idleStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
    Write-Host "CONTAINER_IDLE_STATS=$idleStats"

    Write-Host "`n==> [5/5] Measuring live SPA + M2 Valuation API latencies + atomic backup/verify..."
    $spaResp = Invoke-WebRequest -Uri "http://127.0.0.1:8080/" -UseBasicParsing
    $swResp = Invoke-WebRequest -Uri "http://127.0.0.1:8080/sw.js" -UseBasicParsing
    Write-Host "SPA_STATUS=$($spaResp.StatusCode) LENGTH=$($spaResp.RawContentLength) SW_STATUS=$($swResp.StatusCode)"

    # Verify canonical valuation summary inside Linux container
    $sum = Invoke-RestMethod -Uri "http://127.0.0.1:8080/api/v1/summary?scope=all&asOf=2026-12-11"
    Write-Host "SUMMARY_NET=$($sum.netEur) HEADROOM=$($sum.credit.creditHeadroomEur) STATUS=$($sum.status)"
    if ($sum.netEur -ne "110000.00" -or $sum.credit.creditHeadroomEur -ne "30000.00") {
        throw "Unexpected container valuation summary: net=$($sum.netEur) headroom=$($sum.credit.creditHeadroomEur)"
    }

    # Measure 50 calls each on /summary, /positions, /performance (p50/p95)
    foreach ($ep in @(
        @{ name = "SUMMARY"; url = "http://127.0.0.1:8080/api/v1/summary?scope=all&asOf=2026-12-11" },
        @{ name = "POSITIONS"; url = "http://127.0.0.1:8080/api/v1/positions?scope=all&asOf=2026-12-11" },
        @{ name = "PERFORMANCE"; url = "http://127.0.0.1:8080/api/v1/performance?scope=all&from=2026-01-01&to=2026-12-11" }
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
    $bk = Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:8080/api/v1/admin/backups"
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
Write-Host "`nALL M2 DOCKER VERIFICATIONS PASSED!"
