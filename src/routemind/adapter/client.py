"""Minimal Mihomo GET-only client; raw API data remains in memory."""
import json
from collections.abc import Callable
from typing import Any
from urllib.parse import quote, urlencode

from routemind.adapter import pipe
from routemind.probe.targets import TARGETS

Transport = Callable[[str, float], tuple[int, bytes]]


class ApiError(Exception):
    pass


class HTTPStatusError(ApiError):
    def __init__(self, status: int):
        self.status = status
        super().__init__(f"控制器返回 HTTP {status}。")


class MihomoClient:
    def __init__(self, transport: Transport = pipe.get):
        self._transport = transport

    def _get(self, path: str, timeout: float = 10.0) -> dict[str, Any]:
        status, body = self._transport(path, timeout)
        if status != 200:
            raise HTTPStatusError(status)
        try:
            value = json.loads(body)
        except (ValueError, UnicodeDecodeError) as exc:
            raise ApiError("控制器返回了无效 JSON。") from exc
        if not isinstance(value, dict):
            raise ApiError("控制器返回了非对象 JSON。")
        return value

    def version(self) -> dict[str, Any]:
        return self._get('/version')

    def connections(self) -> dict[str, Any]:
        return self._get('/connections')

    def proxies(self) -> dict[str, Any]:
        value = self._get('/proxies').get('proxies')
        if not isinstance(value, dict):
            raise ApiError("代理列表格式无效。")
        return value

    def delay(self, name: str, url: str, timeout_ms: int = 5000) -> int:
        if not name or not 100 <= timeout_ms <= 30000:
            raise ValueError("节点名不能为空，超时须在 100–30000 毫秒之间。")
        # Arbitrary target URLs are intentionally unsupported.
        if url not in TARGETS.values():
            raise ValueError("仅支持内置的固定测试地址。")
        query = urlencode({'timeout': timeout_ms, 'url': url})
        result = self._get(f'/proxies/{quote(name, safe="")}/delay?{query}', timeout_ms / 1000 + 5)
        delay = result.get('delay')
        if isinstance(delay, bool) or not isinstance(delay, int) or delay < 0:
            raise ApiError("延迟响应格式无效。")
        return delay
