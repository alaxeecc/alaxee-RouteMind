"""Updates for the Windows one-file panel, using GitHub CLI's existing login."""
from collections import deque
from concurrent.futures import FIRST_COMPLETED, ThreadPoolExecutor, wait
from dataclasses import dataclass
from time import monotonic
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import stat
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


def _range_response(raw):
    # curl --include emits a header block for each redirect. Never scan the binary body.
    while True:
        headers, separator, raw = raw.partition(b'\r\n\r\n')
        status = re.match(rb'HTTP/[0-9.]+ (\d{3})\b', headers)
        if not separator or not status:
            return None, [], b''
        code = int(status[1])
        if not (100 <= code < 200 or 300 <= code < 400):
            ranges = re.findall(rb'^Content-Range:([^\r\n]*)', headers, re.I | re.M)
            return code, [value.strip().lower() for value in ranges], raw


def _download_ranges(release, staged, start, stop, deadline):
    # Only public, version-pinned assets. Never pass GitHub credentials to curl.
    if not re.fullmatch(r'v[0-9]+\.[0-9]+', release.tag):
        raise ValueError('Invalid version')
    curl = Path(os.environ['SystemRoot']) / 'System32/curl.exe'
    url = f'https://{REPO}/releases/download/{release.tag}/{ASSET}'
    block = 1024 * 1024

    def fetch(offset, end, attempt):
        length = end - offset + 1
        remaining = deadline - monotonic()
        if remaining <= 0:
            raise TimeoutError('更新下载超时')
        try:
            result = subprocess.run(
                [str(curl), '-q', '--proto', '=https', '--proto-redir', '=https', '-fsSL',
                 '--include', '--suppress-connect-headers', '--max-time', '20',
                 '--range', f'{offset}-{end}', '--max-filesize', str(length), url],
                stdin=subprocess.DEVNULL, capture_output=True, timeout=min(remaining, 22),
                creationflags=subprocess.CREATE_NO_WINDOW)
        except subprocess.TimeoutExpired:
            if attempt == 3:
                raise TimeoutError('更新下载超时') from None
            return b''
        status, ranges, data = _range_response(result.stdout)
        if status == 200 or result.returncode == 63:
            raise ValueError('分段下载失败，请稍后重试')
        if status != 206 or ranges != [f'bytes {offset}-{end}/{release.size}'.encode('ascii')]:
            return b''
        if result.returncode == 0 and len(data) == length:
            return data
        # Only keep a prefix of an exact range after a partial transfer, timeout or reset.
        # The release digest still gates replacement, including across retries.
        if result.returncode in (18, 28, 56) and 0 < len(data) < length:
            return data
        return b''

    # Start with one range. Allow one distinct neighbour if the probe stalls.
    retries = deque()
    active = {}
    probing = True
    limit, clean = 1, 0
    with staged.open('r+b') as stream, ThreadPoolExecutor(max_workers=3) as pool:
        while active or retries or start < stop:
            while len(active) < limit and (retries or start < stop):
                if retries:
                    job = retries.popleft()
                else:
                    job = (start, min(start + block, stop) - 1, 1)
                    start += block
                active[pool.submit(fetch, *job)] = job
            timeout = 0.75 if probing and limit == 1 and start < stop else None
            done, _ = wait(active, return_when=FIRST_COMPLETED, timeout=timeout)
            if not done:
                limit = 2
                continue
            failures = 0
            for future in done:
                offset, end, attempt = active.pop(future)
                data = future.result()
                # Only the coordinator writes, including validated partial prefixes.
                if data:
                    stream.seek(offset)
                    stream.write(data)
                if offset + len(data) <= end:
                    if attempt == 3:
                        raise ValueError('分段下载失败，请稍后重试')
                    retries.append((offset + len(data), end, attempt + 1))
                    failures += 1
                elif attempt == 1:
                    clean += 1
            # Apply losses before refilling. Don't cancel healthy transfers in flight.
            if failures:
                limit, clean = max(1, limit - failures), 0
            elif probing:
                limit, clean = 3, 0
            elif clean >= 2:
                limit, clean = min(3, limit + 1), 0
            # A late probe must not reset the window after an intervening loss.
            probing = False


def _verified(staged, release):
    with staged.open('rb') as stream:
        return (staged.stat().st_size == release.size and
                hashlib.file_digest(stream, 'sha256').hexdigest() == release.sha256)


def download(release, directory):
    folder = Path(tempfile.mkdtemp(prefix='.routemind-', dir=directory))
    staged = folder / ASSET
    try:
        try:
            github('download', release.tag, '--pattern', ASSET, '--dir', str(folder), timeout=45)
        except (subprocess.TimeoutExpired, subprocess.CalledProcessError):
            deadline = monotonic() + 135
            # A killed CLI may leave a sequential prefix. Never trust its contents or
            # resume across sessions. Small fragments aren't worth a repair round trip.
            try:
                info = staged.lstat()
            except FileNotFoundError:
                prefix = 0
            else:
                if (not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or
                        getattr(info, 'st_file_attributes', 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT):
                    raise ValueError('Invalid staged file')
                prefix = info.st_size
            if prefix > release.size or (prefix < release.size and prefix < 64 * 1024):
                staged.unlink(missing_ok=True)
                staged.touch(exist_ok=False)
                prefix = 0
            if prefix < release.size:
                _download_ranges(release, staged, prefix, release.size, deadline)
            if prefix:
                if _verified(staged, release):
                    return staged
                # Replace only the unverified CLI portion, within the same time budget.
                _download_ranges(release, staged, 0, prefix, deadline)
        if not _verified(staged, release):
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
