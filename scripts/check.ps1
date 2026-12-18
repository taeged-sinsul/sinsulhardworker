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
    Write-Host 'Running PocketBase hook tests'
    & $Node --test server/pocketbase/test/*.test.mjs
    if ($LASTEXITCODE -ne 0) { throw "node --test failed with exit code $LASTEXITCODE" }
    Write-Host 'All checks passed.'
} finally {
    $env:CGO_ENABLED = $previousCGO
    Pop-Location
}
