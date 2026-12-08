"""Entry point for the Windows packaged desktop preview."""
import sys

from routemind.desktop.app import GuiError, launch


def _show_error(message: str) -> None:
    try:
        import ctypes
        ctypes.windll.user32.MessageBoxW(0, message, 'RouteMind', 0x10)  # type: ignore[attr-defined]
    except Exception:  # noqa: BLE001 - reporting must not expose traceback or paths
        if sys.stderr is not None:
            print(message, file=sys.stderr)


def main() -> int:
    try:
        return launch()
    except GuiError as exc:
        _show_error(str(exc))
    except Exception:  # noqa: BLE001 - packaged GUI must not expose tracebacks or paths
        _show_error('RouteMind 无法启动，请检查运行环境。')
    return 1


if __name__ == '__main__':
    raise SystemExit(main())
