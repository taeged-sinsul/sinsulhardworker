param(
    [string]$Go = 'go',
    [string]$Node = 'node'
)
$ErrorActionPreference = 'Stop'

function Resolve-CheckTool([string]$Name, [string]$Option) {
    $tool = Get-Command -Name $Name -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if (!$tool) {
        throw "Cannot find '$Name'. Add its directory to PATH or specify the executable with -$Option."
    }
    return $tool.Source
}

# The Ubuntu CI jobs run `go test ./...`, which compiles every package and
# its tests for Linux. Vet and compile them here so a portable file that
# uses a Windows-only symbol fails locally too. cmd/sinsulhardworker is
# Windows-only, so only the internal packages are built.
function Invoke-LinuxCheck {
    $saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH }
    $out = Join-Path ([IO.Path]::GetTempPath()) ("shw-linux-check-" + [guid]::NewGuid().ToString('N'))
    try {
        $env:GOOS = 'linux'
        $env:GOARCH = 'amd64'
        Write-Host 'Running go vet (linux/amd64)'
        & $Go vet ./...
        if ($LASTEXITCODE -ne 0) { throw "linux go vet failed with exit code $LASTEXITCODE" }
        Write-Host 'Building packages (linux/amd64)'
        & $Go build ./internal/...
        if ($LASTEXITCODE -ne 0) { throw "linux go build failed with exit code $LASTEXITCODE" }
        Write-Host 'Compiling tests (linux/amd64)'
        New-Item -ItemType Directory -Path $out | Out-Null
        # The trailing slash makes -o a directory, which allows ./...
        & $Go test -c -o "$out/" ./...
        if ($LASTEXITCODE -ne 0) { throw "linux test compile failed with exit code $LASTEXITCODE" }
    } finally {
        $env:GOOS = $saved.GOOS
        $env:GOARCH = $saved.GOARCH
        Remove-Item -LiteralPath $out -Recurse -Force -ErrorAction SilentlyContinue
    }
}

$Go = Resolve-CheckTool $Go 'Go'
$Node = Resolve-CheckTool $Node 'Node'
Push-Location (Join-Path $PSScriptRoot '..')
$previousCGO = $env:CGO_ENABLED
try {
    $env:CGO_ENABLED = '0'
    Write-Host 'Running Go tests (CGO disabled)'
    & $Go test -count=1 ./...
    if ($LASTEXITCODE -ne 0) { throw "go test failed with exit code $LASTEXITCODE" }
    Write-Host 'Running go vet'
    & $Go vet ./...
    if ($LASTEXITCODE -ne 0) { throw "go vet failed with exit code $LASTEXITCODE" }
    Invoke-LinuxCheck
    Write-Host 'Running PocketBase hook tests'
    & $Node --test server/pocketbase/test/*.test.mjs
    if ($LASTEXITCODE -ne 0) { throw "node --test failed with exit code $LASTEXITCODE" }
    Write-Host 'All checks passed.'
} finally {
    $env:CGO_ENABLED = $previousCGO
    Pop-Location
}
