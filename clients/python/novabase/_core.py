"""Request building and response parsing shared by the sync and async clients."""
from __future__ import annotations

import json
from typing import Any, Dict, Iterator, Optional

import httpx

from .errors import NovaBaseError
from .models import AuthResult, ChatResult, FeedResult, ListResult, Record, RenderedPrompt


def build_headers(token: Optional[str], api_key: Optional[str]) -> Dict[str, str]:
    h: Dict[str, str] = {}
    if token:
        h["Authorization"] = token
    if api_key:
        h["X-API-Key"] = api_key
    return h


def check(resp: httpx.Response) -> Any:
    if resp.status_code >= 400:
        try:
            body = resp.json()
            raise NovaBaseError(resp.status_code, str(body.get("message", resp.text)), body.get("data"))
        except ValueError:
            raise NovaBaseError(resp.status_code, resp.text[:300])
    if resp.status_code == 204 or not resp.content:
        return None
    ct = resp.headers.get("content-type", "")
    return resp.json() if "json" in ct else resp.text


def list_params(page: int, per_page: int, filter: Optional[str], sort: Optional[str], expand: Optional[str], fields: Optional[str]) -> Dict[str, Any]:
    p: Dict[str, Any] = {"page": page, "perPage": per_page}
    for k, v in (("filter", filter), ("sort", sort), ("expand", expand), ("fields", fields)):
        if v:
            p[k] = v
    return p


def parse_sse(lines: Iterator[str]) -> Iterator[Dict[str, Any]]:
    """Yield the JSON objects of an OpenAI style ``data:`` event stream."""
    for line in lines:
        if not line.startswith("data:"):
            continue
        data = line[5:].strip()
        if data == "[DONE]":
            return
        try:
            yield json.loads(data)
        except ValueError:
            continue
