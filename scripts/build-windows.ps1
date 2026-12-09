# Build only; does not run the app or modify Clash Party settings.
# Requires Windows, uv, and Python 3.12 or 3.13. PyInstaller replaces dist/RouteMind.
$ErrorActionPreference = 'Stop'
if ([Environment]::OSVersion.Platform -ne [PlatformID]::Win32NT) {
    throw 'This build script requires Windows.'
}
if (-not (Get-Command uv -ErrorAction SilentlyContinue)) {
    throw 'uv was not found in PATH.'
}
$projectRoot = Split-Path -Parent $PSScriptRoot
Push-Location $projectRoot
try {
    Write-Host 'Installing locked build dependencies...'
    & uv sync --locked --group build
    if ($LASTEXITCODE -ne 0) { throw 'uv sync failed; build stopped.' }
    Write-Host 'Building desktop preview; dist/RouteMind will be replaced.'
    & uv run --locked --group build pyinstaller --noconfirm --clean --onedir --windowed `
        --name RouteMind --paths src src/routemind/desktop_launcher.py
    if ($LASTEXITCODE -ne 0) { throw 'PyInstaller failed; build stopped.' }
    Write-Host 'Building separate console executable for manual shadow experiments.'
    & uv run --locked --group build pyinstaller --noconfirm --clean --onedir --console `
        --name RouteMind-cli --paths src src/routemind/cli_launcher.py
    if ($LASTEXITCODE -ne 0) { throw 'CLI PyInstaller failed; build stopped.' }
    Move-Item -LiteralPath 'dist/RouteMind-cli' -Destination 'dist/RouteMind/cli'
    Write-Host 'Build complete: dist/RouteMind/RouteMind.exe and cli/RouteMind-cli.exe'
    Write-Host 'Keep the entire RouteMind folder together; this is not a single-file build.'
} finally {
    Pop-Location
}
