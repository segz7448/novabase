from typing import Any, Dict


class NovaBaseError(Exception):
    """Raised for every non-2xx answer. ``status``, ``message`` and ``data`` come from the server's JSON error body."""

    def __init__(self, status: int, message: str, data: Dict[str, Any] | None = None):
        super().__init__(f"{status}: {message}")
        self.status = status
        self.message = message
        self.data = data or {}
