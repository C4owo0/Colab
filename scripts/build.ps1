<#
.SYNOPSIS
    Builds the SvelteKit static UI and embeds it into the single-binary Go `vault-server.exe`.
#>
param(
    [switch]$SkipTests,
    [string]$GoBin = ""
)

$ErrorActionPreference = "Stop"
$RepoRoot = Split-Path -Parent $PSScriptRoot

if (-not $GoBin) {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) {
        $GoBin = $cmd.Source
    } elseif (Test-Path "$env:LOCALAPPDATA\Programs\go\bin\go.exe") {
        $GoBin = "$env:LOCALAPPDATA\Programs\go\bin\go.exe"
    } else {
        throw "Go toolchain not found on PATH or in %LOCALAPPDATA%\Programs\go\bin\go.exe"
    }
}

Write-Host "==> [1/3] Building SvelteKit frontend into backend/internal/webui/dist..." -ForegroundColor Cyan
Push-Location (Join-Path $RepoRoot "web")
try {
    if (-not (Test-Path "node_modules")) {
        npm install --no-audit --no-fund
        if ($LASTEXITCODE -ne 0) { throw "npm install failed" }
    }
    if (-not $SkipTests) {
        npm run test
        if ($LASTEXITCODE -ne 0) { throw "frontend vitest failed" }
        npm run check
        if ($LASTEXITCODE -ne 0) { throw "svelte-check failed" }
    }
    npm run build
    if ($LASTEXITCODE -ne 0) { throw "frontend build failed" }
} finally {
    Pop-Location
}

Write-Host "==> [2/3] Testing & building Go single binary..." -ForegroundColor Cyan
Push-Location (Join-Path $RepoRoot "backend")
try {
    if (-not $SkipTests) {
        & $GoBin test ./...
        if ($LASTEXITCODE -ne 0) { throw "go test failed" }
    }
    $outExe = Join-Path $RepoRoot "vault-server.exe"
    & $GoBin build -ldflags="-s -w" -o $outExe ./cmd/vault-server
    if ($LASTEXITCODE -ne 0) { throw "go build failed" }
    Write-Host "==> [3/3] Built $outExe" -ForegroundColor Green
    Get-Item $outExe | Select-Object FullName, Length, LastWriteTime
} finally {
    Pop-Location
}
