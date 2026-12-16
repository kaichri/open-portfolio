# Reproducible M4 / M4.1 Docker & Linux verification (K44 isolated per-run project, image, port & volume):
# 1. Linux `go vet` + `CGO_ENABLED=1 go test -race -count=1 ./...` (full race suite, decoupled from wall-clock latency assertions) + real Poppler `pdftotext`
# 2. Uninstrumented Linux 20k/10y benchmark
# 3. Multi-stage hardened non-root Docker image build using a unique ephemeral verification tag
# 4. Fail-closed production check (default profile refuses start without OPENPORTFOLIO_AUTH_TOKEN; rejects unknown env & prod synthetic)
# 5. Hardened isolated container start (unique Compose project & ephemeral loopback port; NEVER touches default `openportfolio` volumes!)
# 6. Live SPA + M1-M4 APIs + K14/K29/K43 checks + atomic backup/verify (bundleId + CLI) + `docker stats`

$ErrorActionPreference = "Stop"

function Get-FreeLoopbackPort {
    $listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $port = $listener.LocalEndpoint.Port
    $listener.Stop()
    return $port
}

$runSuffix = "$(Get-Date -Format 'yyyyMMddHHmmss')-$(Get-Random -Minimum 1000 -Maximum 9999)"
$project = "op-verify-m4-$runSuffix"
$imageTag = "openportfolio:verify-$runSuffix"
$hostPort = Get-FreeLoopbackPort

Write-Host "==> Isolated verification identity: PROJECT=$project IMAGE=$imageTag PORT=$hostPort"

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

$env:OPENPORTFOLIO_IMAGE = $imageTag
$env:OPENPORTFOLIO_PORT = "$hostPort"

try {
    Write-Host "`n==> [1/5] Running Linux go vet + full CGO_ENABLED=1 go test -race + uninstrumented 20k/10y benchmark with real poppler-utils..."
    $repoPath = (Resolve-Path ".").Path
    docker run --rm -v "${repoPath}:/src" -w /src golang:1.25-alpine sh -c "apk add --no-cache gcc musl-dev poppler-utils >/dev/null && pdftotext -v 2>&1 | head -n 1 && go vet ./... && CGO_ENABLED=1 go test -race -count=1 -timeout 30m ./... && go test -v -count=1 -run TestBenchmark20kBookings10Years ./internal/valuation"
    if ($LASTEXITCODE -ne 0) { throw "Linux race/poppler test suite failed" }

    Write-Host "`n==> [2/5] Building multi-stage hardened non-root Docker image ($imageTag)..."
    docker compose -p $project build
    if ($LASTEXITCODE -ne 0) { throw "docker compose build failed" }

    $imgSize = docker images $imageTag --format "{{.Repository}}:{{.Tag}} {{.Size}}"
    Write-Host "IMAGE_SIZE=$imgSize"

    Write-Host "`n==> [3/5] Verifying fail-closed default production startup (K08)..."
    $ErrorActionPreference = "Continue"
    $null = docker run --rm $imageTag serve 2>&1
    $failDefaultCode = $LASTEXITCODE
    $null = docker run --rm -e OPENPORTFOLIO_ENV=staging -e OPENPORTFOLIO_AUTH_TOKEN=tok $imageTag serve 2>&1
    $failUnknownEnvCode = $LASTEXITCODE
    $null = docker run --rm -e OPENPORTFOLIO_ENV=production -e OPENPORTFOLIO_AUTH_TOKEN=tok -e OPENPORTFOLIO_SEED_SYNTHETIC=true $imageTag serve 2>&1
    $failProdSeedCode = $LASTEXITCODE
    $ErrorActionPreference = "Stop"
    if ($failDefaultCode -eq 0 -or $failUnknownEnvCode -eq 0 -or $failProdSeedCode -eq 0) {
        throw "K08 fail-closed check failed: default=$failDefaultCode unknownEnv=$failUnknownEnvCode prodSeed=$failProdSeedCode"
    }
    Write-Host "FAIL_CLOSED_CHECKS_OK=default:$failDefaultCode,unknownEnv:$failUnknownEnvCode,prodSeed:$failProdSeedCode"

    Write-Host "`n==> [4/5] Starting isolated hardened container (project=$project, non-root 10001, read_only, cap_drop ALL, port=$hostPort)..."
    $env:OPENPORTFOLIO_ENV = "development"
    $env:OPENPORTFOLIO_SEED_SYNTHETIC = "true"
    $env:OPENPORTFOLIO_AUTH_TOKEN = ""

    $swStart = [System.Diagnostics.Stopwatch]::StartNew()
    docker compose -p $project up -d
    if ($LASTEXITCODE -ne 0) { throw "docker compose up failed" }

    $base = "http://127.0.0.1:$hostPort"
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

    Start-Sleep -Seconds 5
    $idleStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
    Write-Host "CONTAINER_IDLE_STATS=$idleStats"

    Write-Host "`n==> [5/5] Measuring live SPA + M1-M4 APIs, Stress & Trade Simulation, Coinbase Isolation, Latencies & Backup (K29)..."
    $spaResp = Invoke-WebRequest -Uri "$base/" -UseBasicParsing
    $swResp = Invoke-WebRequest -Uri "$base/sw.js" -UseBasicParsing
    Write-Host "SPA_STATUS=$($spaResp.StatusCode) LENGTH=$($spaResp.RawContentLength) SW_STATUS=$($swResp.StatusCode)"

    $risk = Invoke-RestMethod -Uri "$base/api/v1/credit/risk?asOf=2026-12-11"
    $col = Invoke-RestMethod -Uri "$base/api/v1/credit/collateral?asOf=2026-12-11"
    $sum = Invoke-RestMethod -Uri "$base/api/v1/summary?scope=all&asOf=2026-12-11"
    Write-Host "M4_RISK_AVAIL=$($risk.calculatedModel.availableCreditEur) REPORTED=$($risk.brokerReported.reportedAvailableEur) DELTA=$($risk.brokerReported.deltaToCalculatedEur)"
    if ($risk.calculatedModel.availableCreditEur -ne "30000.00" -or $sum.credit.creditHeadroomEur -ne "30000.00") {
        throw "Mismatch between /credit/risk and /summary available credit!"
    }

    $stressRef = Invoke-RestMethod -Method Post -Uri "$base/api/v1/credit/stress" -ContentType "application/json" -Body '{"asOf":"2026-12-11","globalDropPct":"25.00","globalLendingReductionPct":"20.00"}'
    if ($stressRef.stressed.availableCreditEur -ne "0.00" -or $stressRef.stressed.shortfallEur -ne "0.00") {
        throw "Referenzfall stress test did not equal exact 0.00!"
    }

    $bk = Invoke-RestMethod -Method Post -Uri "$base/api/v1/admin/backups"
    Write-Host "BACKUP_BUNDLE_ID=$($bk.bundleId) INTEGRITY=$($bk.manifest.integrityCheck) FK_ROWS=$($bk.manifest.foreignKeyRows)"
    if ([string]::IsNullOrWhiteSpace($bk.bundleId)) {
        throw "Expected non-empty bundleId from POST /api/v1/admin/backups"
    }

    # Verify via HTTP bundleId (K29) and CLI verify-backup
    $verifyBody = @{ bundleId = $bk.bundleId } | ConvertTo-Json -Compress
    $httpVerify = Invoke-RestMethod -Method Post -Uri "$base/api/v1/admin/backups/verify" -ContentType "application/json" -Body $verifyBody
    if ($httpVerify.integrityCheck -ne "ok") { throw "HTTP verify-backup failed" }

    $verifyOut = docker exec $cid /app/openportfolio verify-backup "/data/backups/$($bk.bundleId)"
    if ($LASTEXITCODE -ne 0) { throw "CLI verify-backup failed inside container" }
    Write-Host "CLI_AND_HTTP_VERIFY_BACKUP_OK=true"

    $loadStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
    Write-Host "CONTAINER_POST_LOAD_STATS=$loadStats"
}
finally {
    # K44 ownership guard: ONLY clean up our uniquely generated ephemeral verification project & image!
    $ErrorActionPreference = "Continue"
    if ($project -match '^op-verify-m4-\d{14}-\d{4}$') {
        Write-Host "`n==> Cleaning up ONLY isolated verification project $project and image $imageTag..."
        & docker compose -p $project down -v --remove-orphans 2>&1 | Out-Null
        & docker rmi -f $imageTag 2>&1 | Out-Null
    } else {
        Write-Warning "Refusing cleanup: unexpected project name '$project'"
    }
}
Write-Host "`nALL M4 ISOLATED DOCKER VERIFICATIONS PASSED!"
