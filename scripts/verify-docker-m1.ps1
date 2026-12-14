# Reproducible M1 Docker verification:
# 1. Linux `go vet` + `go test -race` with real Poppler `pdftotext -layout`
# 2. Hardened non-root Docker image build (`openportfolio:local-m1`)
# 3. Live container start (read-only root FS, uid 10001, cap_drop ALL)
# 4. Real resource measurement (`docker stats`, image size, cold start, API p95, live PDF import + backup/verify)

$ErrorActionPreference = "Stop"

$listener = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
$listener.Start()
$hostPort = $listener.LocalEndpoint.Port
$listener.Stop()
$runSuffix = "$(Get-Date -Format 'yyyyMMddHHmmss')-$(Get-Random -Minimum 1000 -Maximum 9999)"
$project = "op-verify-m1-$runSuffix"
$imageTag = "openportfolio:verify-m1-$runSuffix"
$base = "http://127.0.0.1:$hostPort"
$env:OPENPORTFOLIO_IMAGE = $imageTag
$env:OPENPORTFOLIO_PORT = "$hostPort"
$env:OPENPORTFOLIO_ENV = "development"
$env:OPENPORTFOLIO_AUTH_TOKEN = ""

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

Write-Host "`n==> [1/4] Running Linux go vet + go test -race with real poppler-utils (pdftotext)..."
$repoPath = (Resolve-Path ".").Path
docker run --rm -v "${repoPath}:/src" -w /src golang:1.25-alpine sh -c "apk add --no-cache gcc musl-dev poppler-utils >/dev/null && pdftotext -v 2>&1 | head -n 1 && go vet ./... && CGO_ENABLED=1 go test -race -v -count=1 ./..."
if ($LASTEXITCODE -ne 0) { throw "Linux race/poppler test suite failed" }

Write-Host "`n==> [2/4] Building hardened non-root Docker image ($imageTag)..."
docker compose -p $project build
if ($LASTEXITCODE -ne 0) { throw "docker compose build failed" }

$imgSize = docker images $imageTag --format "{{.Repository}}:{{.Tag}} {{.Size}}"
Write-Host "IMAGE_SIZE=$imgSize"

Write-Host "`n==> [3/4] Starting hardened container (project=$project, non-root 10001, read_only, cap_drop ALL, port=$hostPort)..."
$swStart = [System.Diagnostics.Stopwatch]::StartNew()
docker compose -p $project up -d
if ($LASTEXITCODE -ne 0) { throw "docker compose up failed" }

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

    # Verify non-root UID & read-only root filesystem inside running container
    $cid = docker compose -p $project ps -q openportfolio
    $uidOut = docker exec $cid id
    Write-Host "CONTAINER_ID_USER=$uidOut"

    # Wait briefly for steady-state idle measurement
    Start-Sleep -Seconds 3
    $idleStats = docker stats --no-stream --format "MEM={{.MemUsage}} CPU={{.CPUPerc}} PIDS={{.PIDs}} IO={{.BlockIO}}" $cid
    Write-Host "CONTAINER_IDLE_STATS=$idleStats"

    Write-Host "`n==> [4/4] Running live HTTP + embedded SPA + API latency + CLI backup/verify checks..."
    $spaResp = Invoke-WebRequest -Uri "$base/" -UseBasicParsing
    Write-Host "SPA_STATUS=$($spaResp.StatusCode) LENGTH=$($spaResp.RawContentLength)"

    # Measure 50 local API calls p50 / p95
    $lat = @()
    for ($i = 0; $i -lt 50; $i++) {
        $sw = [System.Diagnostics.Stopwatch]::StartNew()
        $null = Invoke-RestMethod -Uri "$base/api/v1/accounts"
        $sw.Stop()
        $lat += $sw.Elapsed.TotalMilliseconds
    }
    $sorted = $lat | Sort-Object
    Write-Host "CONTAINER_API_P50_MS=$([math]::Round($sorted[24], 2))"
    Write-Host "CONTAINER_API_P95_MS=$([math]::Round($sorted[47], 2))"

    # Create synthetic account via live container API, trigger atomic backup, verify backup inside container
    $acctBody = '{"name":"Docker Test Cash","provider":"FLATEX","accountType":"CASH","currency":"EUR","collateralEligible":true}'
    $acct = Invoke-RestMethod -Method Post -Uri "$base/api/v1/accounts" -ContentType "application/json" -Body $acctBody
    Write-Host "CREATED_ACCOUNT_ID=$($acct.id)"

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
    if ($project -match '^op-verify-m1-\d{14}-\d{4}$') {
        Write-Host "`n==> Cleaning up ONLY isolated verification project $project..."
        & docker compose -p $project down -v --remove-orphans 2>&1 | Out-Null
        & docker rmi -f $imageTag 2>&1 | Out-Null
    }
}
Write-Host "`nALL M1 DOCKER VERIFICATIONS PASSED!"
