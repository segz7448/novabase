"""NovaBase Python client: ``NovaBase`` (sync) and ``AsyncNovaBase`` (async). Generated from one template."""
from __future__ import annotations

from urllib.parse import quote

from typing import Any, Dict, List, Optional

import httpx

from ._core import build_headers, check, list_params
from .errors import NovaBaseError
from .models import AuthResult, BroadcastHistory, ChatResult, FeedResult, FlagEvaluation, Job, ListResult, PasswordlessChallenge, PresenceRoster, Record, RenderedPrompt, VectorBucket, VectorBucketHit

class NovaBase:
    """Synchronous NovaBase client.

    Pass ``api_key`` for an API key (``nbk_...``) and/or sign in with
    ``auth_with_password``. A token is kept on the client and sent on every call.
    """

    def __init__(self, base_url: str, *, api_key: Optional[str] = None, token: Optional[str] = None, timeout: float = 30.0):
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.token = token
        self._http = httpx.Client(base_url=self.base_url, timeout=timeout)

    # -- plumbing
    def _req(self, method: str, path: str, *, params: Optional[Dict[str, Any]] = None, json_body: Any = None, headers: Optional[Dict[str, str]] = None) -> Any:
        r = self._http.request(method, path, params=params, json=json_body, headers={**build_headers(self.token, self.api_key), **(headers or {})})
        return check(r)

    def close(self) -> None:
        self._http.close()

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()

    # -- auth
    def auth_with_password(self, collection: str, identity: str, password: str) -> AuthResult:
        """Sign in an auth record. Use collection ``_superusers`` for an admin."""
        res = AuthResult(**self._req("POST", f"/api/collections/{collection}/auth-with-password", json_body={"identity": identity, "password": password}))
        self.token = res.token
        return res

    # -- server features
    def presence(self, room: Optional[str] = None) -> PresenceRoster:
        path = "/api/novabase/presence" + ("/" + quote(room, safe="") if room else "")
        return PresenceRoster.model_validate(self._req("GET", path))

    def evaluate_flag(self, key: str) -> FlagEvaluation:
        path = f"/api/novabase/flags/{quote(key, safe='')}/evaluate"
        return FlagEvaluation.model_validate(self._req("GET", path))

    def vector_buckets(self) -> List[VectorBucket]:
        result = self._req("GET", "/api/novabase/vector-buckets")
        return [VectorBucket.model_validate(b) for b in result]

    def create_vector_bucket(self, name: str, *, dimensions: int, metric: str = "cosine") -> VectorBucket:
        path = f"/api/novabase/vector-buckets/{quote(name, safe='')}"
        return VectorBucket.model_validate(self._req("POST", path, json_body={"dimensions": dimensions, "metric": metric}))

    def put_bucket_vector(self, bucket: str, key: str, vector: List[float]) -> None:
        path = f"/api/novabase/vector-buckets/{quote(bucket, safe='')}/items/{quote(key, safe='')}"
        self._req("PUT", path, json_body={"vector": vector})

    def search_vector_bucket(self, name: str, vector: List[float], *, limit: int = 10) -> List[VectorBucketHit]:
        path = f"/api/novabase/vector-buckets/{quote(name, safe='')}/search"
        result = self._req("POST", path, json_body={"vector": vector, "limit": limit})
        return [VectorBucketHit.model_validate(h) for h in result["items"]]

    def request_passwordless(self, collection: str, address: str, *, method: str = "magic") -> PasswordlessChallenge:
        if method not in ("magic", "sms"):
            raise ValueError("method must be magic or sms")
        path = f"/api/novabase/passwordless/{quote(collection, safe='')}/{method}/request"
        return PasswordlessChallenge.model_validate(self._req("POST", path, json_body={"address": address}))

    def verify_passwordless(self, collection: str, challenge_id: str, secret: str, *, phone: Optional[str] = None) -> AuthResult:
        method = "sms" if phone is not None else "magic"
        path = f"/api/novabase/passwordless/{quote(collection, safe='')}/{method}/verify"
        payload = {"challengeId": challenge_id, "secret": secret}
        if phone is not None:
            payload["phone"] = phone
        result = AuthResult.model_validate(self._req("POST", path, json_body=payload))
        self.token = result.token
        return result

    # -- records
    def list(self, collection: str, *, page: int = 1, per_page: int = 30, filter: Optional[str] = None, sort: Optional[str] = None, expand: Optional[str] = None, fields: Optional[str] = None) -> ListResult:
        return ListResult(**self._req("GET", f"/api/collections/{collection}/records", params=list_params(page, per_page, filter, sort, expand, fields)))

    def get(self, collection: str, record_id: str, *, expand: Optional[str] = None) -> Record:
        return Record(**self._req("GET", f"/api/collections/{collection}/records/{record_id}", params={"expand": expand} if expand else None))

    def first(self, collection: str, filter: str, **kw: Any) -> Optional[Record]:
        res = self.list(collection, per_page=1, filter=filter, **kw)
        return res.items[0] if res.items else None

    def create(self, collection: str, data: Dict[str, Any]) -> Record:
        return Record(**self._req("POST", f"/api/collections/{collection}/records", json_body=data))

    def update(self, collection: str, record_id: str, data: Dict[str, Any]) -> Record:
        return Record(**self._req("PATCH", f"/api/collections/{collection}/records/{record_id}", json_body=data))

    def delete(self, collection: str, record_id: str) -> None:
        self._req("DELETE", f"/api/collections/{collection}/records/{record_id}")

    def list_all(self, collection: str, *, filter: Optional[str] = None, sort: Optional[str] = None, batch: int = 200) -> List[Record]:
        """Fetch every page and return all matching records."""
        out: List[Record] = []
        page = 1
        while True:
            res = self.list(collection, page=page, per_page=batch, filter=filter, sort=sort)
            out.extend(res.items)
            if page >= res.totalPages:
                return out
            page += 1

    # -- NovaBase features
    def call_function(self, name: str, body: Any = None, *, method: str = "POST") -> Any:
        """Call a NovaFunction at /api/novabase/fn/{name}."""
        return self._req(method, f"/api/novabase/fn/{name}", json_body=body)

    def enqueue(self, queue: str, payload: Any, *, delay: Optional[int] = None, priority: Optional[int] = None, dedupe_key: Optional[str] = None) -> Job:
        body: Dict[str, Any] = {"payload": payload}
        for k, v in (("delay", delay), ("priority", priority), ("dedupe_key", dedupe_key)):
            if v is not None:
                body[k] = v
        return Job(**self._req("POST", f"/api/novabase/queues/{queue}/enqueue", json_body=body))

    def publish(self, channel: str, message: Any, *, idempotency_key: Optional[str] = None) -> Any:
        return self._req("POST", f"/api/novabase/broadcast/{channel}", json_body=message,
                         headers={"Idempotency-Key": idempotency_key} if idempotency_key is not None else None)

    def broadcast_history(self, channel: str, *, after: Optional[str] = None, limit: int = 50) -> BroadcastHistory:
        """Read the latest retained messages or resume after an ID. A history gap raises NovaBaseError (409)."""
        params: Dict[str, Any] = {"limit": limit}
        if after is not None:
            params["after"] = after
        return BroadcastHistory(**self._req("GET", f"/api/novabase/broadcast/{channel}/history", params=params))

    def vector_search(self, collection: str, *, field: str, text: Optional[str] = None, vector: Optional[List[float]] = None, limit: int = 10) -> Any:
        body: Dict[str, Any] = {"field": field, "limit": limit}
        if text is not None:
            body["text"] = text
        if vector is not None:
            body["vector"] = vector
        return self._req("POST", f"/api/novabase/vector/{collection}/search", json_body=body)

    def chat(self, messages: List[Dict[str, Any]], *, provider: Optional[str] = None, model: Optional[str] = None, **extra: Any) -> ChatResult:
        """Ask the AI proxy (OpenAI-compatible). The provider key stays on the server."""
        body: Dict[str, Any] = {"messages": messages, **extra}
        if provider:
            body["provider"] = provider
        if model:
            body["model"] = model
        return ChatResult(**self._req("POST", "/api/novabase/ai/chat", json_body=body))

    def render_prompt(self, name: str, vars: Optional[Dict[str, Any]] = None, *, version: Optional[int] = None) -> RenderedPrompt:
        body: Dict[str, Any] = {"vars": vars or {}}
        if version:
            body["version"] = version
        return RenderedPrompt(**self._req("POST", f"/api/novabase/prompts/{name}/render", json_body=body))

    def feed(self, name: str, *, limit: int = 20) -> FeedResult:
        return FeedResult(**self._req("GET", f"/api/novabase/feeds/{name}/items", params={"limit": limit}))

    def feed_event(self, feed: str, item: str, type: str) -> None:
        self._req("POST", f"/api/novabase/feeds/{feed}/events", json_body={"item": item, "type": type})

    def mute(self, kind: str, value: str) -> str:
        """Mute an author or a term for the signed-in user. Returns the mute id."""
        return (self._req("POST", "/api/novabase/feed/mutes", json_body={"kind": kind, "value": value}))["id"]

    def unmute(self, mute_id: str) -> None:
        self._req("DELETE", f"/api/novabase/feed/mutes/{mute_id}")

    def health(self) -> Dict[str, Any]:
        return self._req("GET", "/api/health")

class AsyncNovaBase:
    """Asynchronous NovaBase client (use ``async with``).

    Pass ``api_key`` for an API key (``nbk_...``) and/or sign in with
    ``auth_with_password``. A token is kept on the client and sent on every call.
    """

    def __init__(self, base_url: str, *, api_key: Optional[str] = None, token: Optional[str] = None, timeout: float = 30.0):
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.token = token
        self._http = httpx.AsyncClient(base_url=self.base_url, timeout=timeout)

    # -- plumbing
    async def _req(self, method: str, path: str, *, params: Optional[Dict[str, Any]] = None, json_body: Any = None, headers: Optional[Dict[str, str]] = None) -> Any:
        r = await self._http.request(method, path, params=params, json=json_body, headers={**build_headers(self.token, self.api_key), **(headers or {})})
        return check(r)

    async def close(self) -> None:
        await self._http.aclose()

    async def __aenter__(self):
        return self

    async def __aexit__(self, *exc):
        await self.close()

    # -- auth
    async def auth_with_password(self, collection: str, identity: str, password: str) -> AuthResult:
        """Sign in an auth record. Use collection ``_superusers`` for an admin."""
        res = AuthResult(**await self._req("POST", f"/api/collections/{collection}/auth-with-password", json_body={"identity": identity, "password": password}))
        self.token = res.token
        return res

    # -- server features
    async def presence(self, room: Optional[str] = None) -> PresenceRoster:
        path = "/api/novabase/presence" + ("/" + quote(room, safe="") if room else "")
        return PresenceRoster.model_validate(await self._req("GET", path))

    async def evaluate_flag(self, key: str) -> FlagEvaluation:
        path = f"/api/novabase/flags/{quote(key, safe='')}/evaluate"
        return FlagEvaluation.model_validate(await self._req("GET", path))

    async def vector_buckets(self) -> List[VectorBucket]:
        result = await self._req("GET", "/api/novabase/vector-buckets")
        return [VectorBucket.model_validate(b) for b in result]

    async def create_vector_bucket(self, name: str, *, dimensions: int, metric: str = "cosine") -> VectorBucket:
        path = f"/api/novabase/vector-buckets/{quote(name, safe='')}"
        return VectorBucket.model_validate(await self._req("POST", path, json_body={"dimensions": dimensions, "metric": metric}))

    async def put_bucket_vector(self, bucket: str, key: str, vector: List[float]) -> None:
        path = f"/api/novabase/vector-buckets/{quote(bucket, safe='')}/items/{quote(key, safe='')}"
        await self._req("PUT", path, json_body={"vector": vector})

    async def search_vector_bucket(self, name: str, vector: List[float], *, limit: int = 10) -> List[VectorBucketHit]:
        path = f"/api/novabase/vector-buckets/{quote(name, safe='')}/search"
        result = await self._req("POST", path, json_body={"vector": vector, "limit": limit})
        return [VectorBucketHit.model_validate(h) for h in result["items"]]

    async def request_passwordless(self, collection: str, address: str, *, method: str = "magic") -> PasswordlessChallenge:
        if method not in ("magic", "sms"):
            raise ValueError("method must be magic or sms")
        path = f"/api/novabase/passwordless/{quote(collection, safe='')}/{method}/request"
        return PasswordlessChallenge.model_validate(await self._req("POST", path, json_body={"address": address}))

    async def verify_passwordless(self, collection: str, challenge_id: str, secret: str, *, phone: Optional[str] = None) -> AuthResult:
        method = "sms" if phone is not None else "magic"
        path = f"/api/novabase/passwordless/{quote(collection, safe='')}/{method}/verify"
        payload = {"challengeId": challenge_id, "secret": secret}
        if phone is not None:
            payload["phone"] = phone
        result = AuthResult.model_validate(await self._req("POST", path, json_body=payload))
        self.token = result.token
        return result

    # -- records
    async def list(self, collection: str, *, page: int = 1, per_page: int = 30, filter: Optional[str] = None, sort: Optional[str] = None, expand: Optional[str] = None, fields: Optional[str] = None) -> ListResult:
        return ListResult(**await self._req("GET", f"/api/collections/{collection}/records", params=list_params(page, per_page, filter, sort, expand, fields)))

    async def get(self, collection: str, record_id: str, *, expand: Optional[str] = None) -> Record:
        return Record(**await self._req("GET", f"/api/collections/{collection}/records/{record_id}", params={"expand": expand} if expand else None))

    async def first(self, collection: str, filter: str, **kw: Any) -> Optional[Record]:
        res = await self.list(collection, per_page=1, filter=filter, **kw)
        return res.items[0] if res.items else None

    async def create(self, collection: str, data: Dict[str, Any]) -> Record:
        return Record(**await self._req("POST", f"/api/collections/{collection}/records", json_body=data))

    async def update(self, collection: str, record_id: str, data: Dict[str, Any]) -> Record:
        return Record(**await self._req("PATCH", f"/api/collections/{collection}/records/{record_id}", json_body=data))

    async def delete(self, collection: str, record_id: str) -> None:
        await self._req("DELETE", f"/api/collections/{collection}/records/{record_id}")

    async def list_all(self, collection: str, *, filter: Optional[str] = None, sort: Optional[str] = None, batch: int = 200) -> List[Record]:
        """Fetch every page and return all matching records."""
        out: List[Record] = []
        page = 1
        while True:
            res = await self.list(collection, page=page, per_page=batch, filter=filter, sort=sort)
            out.extend(res.items)
            if page >= res.totalPages:
                return out
            page += 1

    # -- NovaBase features
    async def call_function(self, name: str, body: Any = None, *, method: str = "POST") -> Any:
        """Call a NovaFunction at /api/novabase/fn/{name}."""
        return await self._req(method, f"/api/novabase/fn/{name}", json_body=body)

    async def enqueue(self, queue: str, payload: Any, *, delay: Optional[int] = None, priority: Optional[int] = None, dedupe_key: Optional[str] = None) -> Job:
        body: Dict[str, Any] = {"payload": payload}
        for k, v in (("delay", delay), ("priority", priority), ("dedupe_key", dedupe_key)):
            if v is not None:
                body[k] = v
        return Job(**await self._req("POST", f"/api/novabase/queues/{queue}/enqueue", json_body=body))

    async def publish(self, channel: str, message: Any, *, idempotency_key: Optional[str] = None) -> Any:
        return await self._req("POST", f"/api/novabase/broadcast/{channel}", json_body=message,
                         headers={"Idempotency-Key": idempotency_key} if idempotency_key is not None else None)

    async def broadcast_history(self, channel: str, *, after: Optional[str] = None, limit: int = 50) -> BroadcastHistory:
        """Read the latest retained messages or resume after an ID. A history gap raises NovaBaseError (409)."""
        params: Dict[str, Any] = {"limit": limit}
        if after is not None:
            params["after"] = after
        return BroadcastHistory(**await self._req("GET", f"/api/novabase/broadcast/{channel}/history", params=params))

    async def vector_search(self, collection: str, *, field: str, text: Optional[str] = None, vector: Optional[List[float]] = None, limit: int = 10) -> Any:
        body: Dict[str, Any] = {"field": field, "limit": limit}
        if text is not None:
            body["text"] = text
        if vector is not None:
            body["vector"] = vector
        return await self._req("POST", f"/api/novabase/vector/{collection}/search", json_body=body)

    async def chat(self, messages: List[Dict[str, Any]], *, provider: Optional[str] = None, model: Optional[str] = None, **extra: Any) -> ChatResult:
        """Ask the AI proxy (OpenAI-compatible). The provider key stays on the server."""
        body: Dict[str, Any] = {"messages": messages, **extra}
        if provider:
            body["provider"] = provider
        if model:
            body["model"] = model
        return ChatResult(**await self._req("POST", "/api/novabase/ai/chat", json_body=body))

    async def render_prompt(self, name: str, vars: Optional[Dict[str, Any]] = None, *, version: Optional[int] = None) -> RenderedPrompt:
        body: Dict[str, Any] = {"vars": vars or {}}
        if version:
            body["version"] = version
        return RenderedPrompt(**await self._req("POST", f"/api/novabase/prompts/{name}/render", json_body=body))

    async def feed(self, name: str, *, limit: int = 20) -> FeedResult:
        return FeedResult(**await self._req("GET", f"/api/novabase/feeds/{name}/items", params={"limit": limit}))

    async def feed_event(self, feed: str, item: str, type: str) -> None:
        await self._req("POST", f"/api/novabase/feeds/{feed}/events", json_body={"item": item, "type": type})

    async def mute(self, kind: str, value: str) -> str:
        """Mute an author or a term for the signed-in user. Returns the mute id."""
        return (await self._req("POST", "/api/novabase/feed/mutes", json_body={"kind": kind, "value": value}))["id"]

    async def unmute(self, mute_id: str) -> None:
        await self._req("DELETE", f"/api/novabase/feed/mutes/{mute_id}")

    async def health(self) -> Dict[str, Any]:
        return await self._req("GET", "/api/health")
