# CI-only startup/close smoke test; no core connection or visual validation.
param([string]$Exe = 'dist/RouteMind/RouteMind.exe')
$ErrorActionPreference = 'Stop'
$process = Start-Process -FilePath (Resolve-Path $Exe) -PassThru
try {
    $deadline = [DateTime]::UtcNow.AddSeconds(30)
    do {
        Start-Sleep -Milliseconds 250
        $process.Refresh()
        if ($process.HasExited) { throw "Executable exited early with code $($process.ExitCode)" }
    } while ($process.MainWindowHandle -eq 0 -and [DateTime]::UtcNow -lt $deadline)
    if ($process.MainWindowTitle -ne 'RouteMind · 手动测量预览') {
        throw 'The expected application window was not found.'
    }
    if (-not $process.CloseMainWindow()) { throw 'Could not request normal window close.' }
    if (-not $process.WaitForExit(10000)) { throw 'Window did not close in time.' }
    if ($process.ExitCode -ne 0) { throw "Executable failed with code $($process.ExitCode)" }
} finally {
    $process.Refresh()
    if (-not $process.HasExited) { Stop-Process -Id $process.Id -Force }
}
