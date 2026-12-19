param(
    [ValidateSet("all", "backend", "frontend")] [string]$Target = "all",
    [ValidateSet("linux", "windows")] [string[]]$Platform = @("linux"),
    [ValidateSet("amd64", "arm64")] [string[]]$Arch = @("amd64"),
    [string]$Version = "",
    [string]$OutputDir = "dist"
)

$ErrorActionPreference = "Stop"
$repoRoot = Split-Path -Parent $PSScriptRoot
Set-Location -LiteralPath $repoRoot

function Require-Command([string]$Name, [string]$Hint) {
    if (-not (Get-Command $Name -ErrorAction SilentlyContinue)) {
        throw "Missing required command: $Name. $Hint"
    }
}

function New-Directory([string]$Path) {
    if (Test-Path -LiteralPath $Path) {
        Remove-Item -LiteralPath $Path -Recurse -Force
    }
    New-Item -ItemType Directory -Path $Path | Out-Null
}

if (-not $Version) {
    $Version = (Get-Date -AsUTC -Format "yyyyMMddHHmmss")
}
$packageRoot = Join-Path $OutputDir "dux-$Version"
$backendDir = Join-Path $packageRoot "server"
$frontendDir = Join-Path $packageRoot "console"
New-Directory $packageRoot

if ($Target -in @("all", "backend")) {
    Require-Command go "Install Go 1.26 or newer."
    go test ./internal/... ./cmd/... -count=1
    if ($LASTEXITCODE -ne 0) { throw "Backend tests failed" }

    foreach ($os in $Platform) {
        foreach ($arch in $Arch) {
            $suffix = ""
            if ($os -eq "windows") { $suffix = ".exe" }
            $output = Join-Path $backendDir "$os-$arch"
            New-Directory $output
            foreach ($binary in @("master", "minion")) {
                Write-Host "Building $binary for $os/$arch"
                $previousOs = $env:GOOS
                $previousArch = $env:GOARCH
                $previousCgo = $env:CGO_ENABLED
                $env:GOOS = $os
                $env:GOARCH = $arch
                $env:CGO_ENABLED = "0"
                try {
                    go build -trimpath -ldflags "-s -w" -o (Join-Path $output "$binary$suffix") "./cmd/$binary"
                }
                finally {
                    if ($null -eq $previousOs) { Remove-Item Env:GOOS -ErrorAction SilentlyContinue } else { $env:GOOS = $previousOs }
                    if ($null -eq $previousArch) { Remove-Item Env:GOARCH -ErrorAction SilentlyContinue } else { $env:GOARCH = $previousArch }
                    if ($null -eq $previousCgo) { Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue } else { $env:CGO_ENABLED = $previousCgo }
                }
                if ($LASTEXITCODE -ne 0) { throw "Failed to build $binary for $os/$arch" }
            }
        }
    }

    foreach ($directory in @("configs", "contracts", "migrations")) {
        Copy-Item -LiteralPath $directory -Destination (Join-Path $backendDir $directory) -Recurse
    }
    Copy-Item -LiteralPath "go.mod" -Destination $backendDir
    Copy-Item -LiteralPath "go.sum" -Destination $backendDir
}

if ($Target -in @("all", "frontend")) {
    Require-Command npm "Install Node.js and npm."
    Push-Location -LiteralPath "web"
    try {
        npm ci --no-audit --no-fund
        if ($LASTEXITCODE -ne 0) { throw "npm ci failed" }
        npm run api:generate
        if ($LASTEXITCODE -ne 0) { throw "API client generation failed" }
        npm run typecheck
        if ($LASTEXITCODE -ne 0) { throw "Frontend typecheck failed" }
        npm run test
        if ($LASTEXITCODE -ne 0) { throw "Frontend tests failed" }
        npm run build
        if ($LASTEXITCODE -ne 0) { throw "Frontend build failed" }
        Copy-Item -LiteralPath "dist" -Destination $frontendDir -Recurse
    }
    finally {
        Pop-Location
    }
}

$archive = Join-Path $OutputDir "dux-$Version.zip"
if (Test-Path -LiteralPath $archive) {
    Remove-Item -LiteralPath $archive -Force
}
Compress-Archive -Path (Join-Path $packageRoot "*") -DestinationPath $archive
Write-Host "Package created: $archive"
