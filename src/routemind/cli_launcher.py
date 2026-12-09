"""Console entry point for the packaged, manually invoked Windows CLI."""
import sys
from typing import TextIO

from routemind.cli import main


def _configure_stream(stream: TextIO | None) -> None:
    # Frozen Python ignores PYTHONUTF8; redirected Windows consoles may use
    # cp1252, which cannot encode Chinese help and diagnostics. Do not let an
    # unrepresentable character crash the command or expose a traceback.
    if stream is not None and hasattr(stream, 'reconfigure'):
        try:
            stream.reconfigure(encoding='utf-8', errors='backslashreplace')
        except (OSError, ValueError):
            pass


def launch() -> int:
    _configure_stream(sys.stdout)
    _configure_stream(sys.stderr)
    return main()


if __name__ == '__main__':
    raise SystemExit(launch())
