"""Opt-in, isolated Edge windows for the public Hugging Face Models page or home page."""
from __future__ import annotations

import ctypes
import os
from pathlib import Path
import shutil
import socket
import stat
import subprocess
import sys
import tempfile
import threading
import time


HOME = 'https://huggingface.co/'
MODELS = HOME + 'models'


def target(direct: bool) -> str:
    if type(direct) is not bool:
        raise ValueError('打开方式无效。')
    return MODELS if direct else HOME


def system_edge() -> Path:
    # Never search the current directory, PATH or a user profile for an executable.
    for name in ('ProgramFiles(x86)', 'ProgramW6432', 'ProgramFiles'):
        root = Path(os.environ.get(name, ''))
        if root.is_absolute():
            candidate = root / 'Microsoft/Edge/Application/msedge.exe'
            if candidate.is_file():
                return candidate
    raise FileNotFoundError('未找到系统安装的 Microsoft Edge。')


def arguments(profile: Path, port: int, *, direct: bool = False) -> list[str]:
    if type(port) is not int or not 1 <= port <= 65535:
        raise ValueError('本地代理端口无效。')
    url = target(direct)
    args = [f'--user-data-dir={profile}', '--inprivate']
    if not direct:
        args.append('--disable-http2')
    return [
        *args, '--no-first-run', '--disable-background-mode', '--disable-sync',
        '--no-default-browser-check', '--edge-skip-compat-layer-relaunch',
        f'--proxy-server=http://127.0.0.1:{port}', url,
    ]


def _same_directory(profile: Path, original: os.stat_result) -> bool:
    current = profile.lstat()
    return (stat.S_ISDIR(current.st_mode) and original.st_ino != 0 and
            not (getattr(current, 'st_file_attributes', 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT) and
            os.path.samestat(original, current))


def _cleanup(profile: Path, original: os.stat_result) -> None:
    # Edge can briefly keep files locked after exit. Never sweep past sessions.
    closed = profile.with_name(profile.name + '.closed')
    for attempt in range(5):
        try:
            if not _same_directory(profile, original):
                return
            if os.name == 'nt' and profile != closed:
                # Windows refuses to rename a directory with locked children or replace a destination.
                profile = profile.rename(closed)
                if not _same_directory(profile, original):
                    return
            shutil.rmtree(profile)
            return
        except FileNotFoundError:
            return
        except OSError:
            if attempt < 4:
                time.sleep(0.25)


def _launch(edge: Path, args: list[str]) -> subprocess.Popen:
    # A one-file PyInstaller bundle sets a DLL search directory inherited by child processes.
    bundle = getattr(sys, '_MEIPASS', None)
    if os.name == 'nt' and bundle:
        set_directory = ctypes.WinDLL('kernel32', use_last_error=True).SetDllDirectoryW
        set_directory.argtypes = (ctypes.c_wchar_p,)
        if not set_directory(None):
            raise ctypes.WinError(ctypes.get_last_error())
    try:
        return subprocess.Popen([str(edge), *args], cwd=edge.parent)
    finally:
        if os.name == 'nt' and bundle:
            set_directory(bundle)


def open_window(port: int, *, direct: bool = False) -> None:
    edge = system_edge()
    profile = Path(tempfile.mkdtemp(prefix='RouteMind-Edge-')).absolute()
    original = profile.lstat()
    if not _same_directory(profile, original):
        raise OSError('无法确认临时目录，未启动 Edge。')
    try:
        args = arguments(profile, port, direct=direct)
        try:
            with socket.create_connection(('127.0.0.1', port), timeout=0.5):
                pass
        except OSError as error:
            raise OSError('当前代理端口无法连接，请检查核心是否运行后重试。') from error
        process = _launch(edge, args)
    except (OSError, ValueError):
        _cleanup(profile, original)
        raise

    def on_exit():
        process.wait()
        _cleanup(profile, original)

    # Closing the panel must never close a browser or delete a profile still in use.
    threading.Thread(target=on_exit, daemon=True).start()
