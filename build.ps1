param([string]$Go = 'go', [string]$Python = 'python')
$ErrorActionPreference = 'Stop'
Push-Location $PSScriptRoot
try {
    $work = New-Item -ItemType Directory -Path 'build' -Force
    $helper = Join-Path $work.FullName 'routemind-helper.exe'
    & $Go -C tools/helper build -trimpath -ldflags '-s -w -H=windowsgui' -o $helper .
    if ($LASTEXITCODE) { throw 'Go build failed' }
    & $Python -m PyInstaller --noconfirm --onefile --windowed --name RouteMind `
        --distpath dist --workpath build --specpath build --add-binary "$helper;." `
        --add-data "$PSScriptRoot/browser;browser" desktop.py
    if ($LASTEXITCODE) { throw 'Packaging failed' }
} finally {
    Pop-Location
}
