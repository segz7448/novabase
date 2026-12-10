# NovaBase Python client

Official client for [NovaBase](../../README.md). Sync (`NovaBase`) and async (`AsyncNovaBase`) with the same methods, typed models (pydantic), one error type (`NovaBaseError` with `status`, `message`, `data`). The two classes are generated from one template, so they cannot drift.

```bash
pip install ./clients/python      # needs httpx and pydantic
```

```python
from novabase import NovaBase, AsyncNovaBase

with NovaBase("http://127.0.0.1:8090") as nb:
    nb.auth_with_password("users", "ada@example.com", "secret")
    post = nb.create("posts", {"title": "hello"})
    print(post.title, post["id"])
    print(nb.list("posts", filter='title ~ "hel"').totalItems)
    print(nb.chat([{"role": "user", "content": "hi"}], provider="xai").text)   # AI proxy
    print(nb.render_prompt("greet", {"name": "Ada"}).text)                       # prompt library
    print(nb.feed("home", limit=10).items)                                        # feed pipeline

async with AsyncNovaBase("http://127.0.0.1:8090", api_key="nbk_...") as nb:
    rec = await nb.get("posts", "RECORD_ID")
```

Covers: auth, records (list, get, first, create, update, delete, list_all), functions, queues (enqueue), retry-safe broadcast publish (`idempotency_key`), vector search, AI proxy chat, prompt render, feeds (items, events, mutes), health.

Not covered yet: realtime subscriptions, file upload helpers, the resumable upload protocol, backups and admin settings, streaming chat. Tested by `tests/e2e_client.py` against a running binary (see the repo's proof notes).

For missed broadcast messages, use `broadcast_history(channel, after=last_id)`
with either client. See the [broadcast recovery guide](../../docs/broadcast-recovery.md)
for pagination and what to do on a retention gap.

The synchronous and asynchronous clients also provide typed `presence`, `evaluate_flag`, `vector_buckets`, `create_vector_bucket`, `put_bucket_vector`, `search_vector_bucket`, `request_passwordless`, and `verify_passwordless` helpers. A successful passwordless verification updates the client token. The email-link callback and SMS enrollment are described in `docs/passwordless-sign-in.md` in the repository. Upstream JS/Dart compatibility is unchanged; these new typed helpers are Python only.
