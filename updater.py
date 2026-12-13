"""Updates for the Windows one-file panel, using GitHub CLI's existing login."""
from dataclasses import dataclass
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

REPO = 'github.com/alaxeecc/alaxee-RouteMind'
ASSET = 'RouteMind.exe'


@dataclass(frozen=True)
class Release:
    tag: str
    size: int
    sha256: str


def latest(current):
    raw = github('view', '--json', 'tagName,isDraft,isPrerelease,assets', timeout=20)
    info = json.loads(raw)
    tag = info['tagName']
    if info['isDraft'] or info['isPrerelease'] or not re.fullmatch(r'v[0-9]+\.[0-9]+', tag):
        return None
    if tuple(map(int, tag[1:].split('.'))) <= tuple(map(int, current.split('.'))):
        return None
    assets = [a for a in info['assets'] if a['name'] == ASSET]
    if len(assets) != 1:
        raise ValueError('Missing or ambiguous release asset')
    asset = assets[0]
    digest = asset.get('digest') or ''
    if not re.fullmatch('sha256:[0-9a-f]{64}', digest) or not 0 < asset['size'] <= 128 * 1024 * 1024:
        raise ValueError('Invalid release metadata')
    return Release(tag, asset['size'], digest[7:])


def github(*args, timeout):
    # Never pick a gh.exe from the panel's working directory (e.g. Downloads).
    cli = next((str(p) for part in os.get_exec_path()
                if (p := Path(part) / 'gh.exe').is_absolute() and p.is_file()), None)
    if not cli:
        raise FileNotFoundError('GitHub CLI')
    return subprocess.run([cli, 'release', *args, '--repo', REPO], check=True,
                          stdin=subprocess.DEVNULL, capture_output=True, timeout=timeout,
                          env=dict(os.environ, GH_PROMPT_DISABLED='1', GH_NO_UPDATE_NOTIFIER='1'),
                          creationflags=subprocess.CREATE_NO_WINDOW).stdout


def download(release, directory):
    folder = Path(tempfile.mkdtemp(prefix='.routemind-', dir=directory))
    staged = folder / ASSET
    try:
        github('download', release.tag, '--pattern', ASSET, '--dir', str(folder), timeout=180)
        with staged.open('rb') as stream:
            if (staged.stat().st_size != release.size or
                    hashlib.file_digest(stream, 'sha256').hexdigest() != release.sha256):
                raise ValueError('Release verification failed')
        return staged
    except Exception:
        shutil.rmtree(folder, ignore_errors=True)
        raise


# The PyInstaller parent can still hold the EXE after the Tk process exits.
# File.Replace keeps the old file if another instance prevents replacement.
_REPLACE = r'''
$ErrorActionPreference = 'Stop'
$target = $env:RM_PANEL
$source = $env:RM_STAGED
$backup = [IO.Path]::Combine([IO.Path]::GetDirectoryName($source), 'previous.exe')
try {
    $sha = [Security.Cryptography.SHA256]::Create()
    $stream = [IO.File]::OpenRead($source)
    try { $digest = [BitConverter]::ToString($sha.ComputeHash($stream)).Replace('-', '') }
    finally { $stream.Dispose(); $sha.Dispose() }
    if ($digest -ne $env:RM_SHA256) { throw 'Digest mismatch' }
    for ($i = 0; ; $i++) {
        try { [IO.File]::Replace($source, $target, $backup); break }
        catch {
            if ($i -ge 99 -or ![IO.File]::Exists($source)) { throw }
            Start-Sleep -Milliseconds 200
        }
    }
    try {
        $start = [Diagnostics.ProcessStartInfo]::new($target)
        $start.UseShellExecute = $false
        $child = [Diagnostics.Process]::Start($start)
        $child.WaitForExit(1000) | Out-Null
    }
    catch {
        [IO.File]::Replace($backup, $target, $null)
        [Diagnostics.Process]::Start($target) | Out-Null
        throw
    }
} catch {
    if ($env:RM_UPDATE_TEST -eq '1') { throw }
    Add-Type -AssemblyName System.Windows.Forms
    [Windows.Forms.MessageBox]::Show('Update failed. Close other RouteMind windows and retry.', 'RouteMind') | Out-Null
    exit 1
}
'''


def restart(staged, release):
    if not getattr(sys, 'frozen', False):
        raise RuntimeError('Only packaged panels can update')
    shell = Path(os.environ['SystemRoot']) / 'System32/WindowsPowerShell/v1.0/powershell.exe'
    env = dict(os.environ, RM_PANEL=sys.executable, RM_STAGED=str(staged), RM_SHA256=release.sha256,
               PYINSTALLER_RESET_ENVIRONMENT='1')
    return subprocess.Popen([str(shell), '-NoProfile', '-NonInteractive', '-Command', _REPLACE],
                            env=env, creationflags=subprocess.CREATE_NO_WINDOW,
                            stderr=subprocess.PIPE if env.get('RM_UPDATE_TEST') == '1' else None)
