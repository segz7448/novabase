"""End to end: runs against a live NovaBase. Usage: NB_URL=... NB_ADMIN=email NB_PASS=pw python tests/e2e_client.py"""
import asyncio, os, sys
sys.path.insert(0, os.path.join(os.path.dirname(__file__), ".."))
from novabase import AsyncNovaBase, NovaBase, NovaBaseError

URL, ADMIN, PW = os.environ["NB_URL"], os.environ["NB_ADMIN"], os.environ["NB_PASS"]
ok = 0
def check(name, cond):
    global ok
    print(("PASS " if cond else "FAIL ") + name)
    if not cond: sys.exit(1)
    ok += 1

with NovaBase(URL) as nb:
    check("health", nb.health()["code"] == 200)
    try:
        nb.list("posts"); check("unauth list rejected", False)
    except NovaBaseError as e:
        check(f"unauth list rejected ({e.status})", e.status in (400, 403, 404))
    auth = nb.auth_with_password("_superusers", ADMIN, PW)
    check("superuser auth returns typed record", auth.token and auth.record.id)
    r = nb.create("posts", {"title": "one", "author": "ann"})
    check("create returns Record with attr + item access", r.title == "one" and r["author"] == "ann")
    nb.create("posts", {"title": "two", "author": "bob"})
    upd = nb.update("posts", r.id, {"title": "uno"})
    check("update", upd.title == "uno" and nb.get("posts", r.id).title == "uno")
    check("list filter + typed ListResult", nb.list("posts", filter='author = "bob"').totalItems == 1)
    check("first()", nb.first("posts", 'author = "ann"').id == r.id and nb.first("posts", 'author = "zzz"') is None)
    for i in range(5): nb.create("posts", {"title": f"bulk{i}", "author": "cy"})
    check("list_all pages through 3 pages of 3", len(nb.list_all("posts", batch=3)) == 7)
    nb.delete("posts", r.id)
    try:
        nb.get("posts", r.id); check("deleted record gone", False)
    except NovaBaseError as e:
        check(f"deleted record 404 (NovaBaseError.status={e.status})", e.status == 404)
    check("queue enqueue", bool(nb.enqueue("mail", {"to": "x"}, priority=3, dedupe_key="d1").id))
    pr = nb.render_prompt("greet", {"name": "Ada"})
    check("render_prompt", pr.text == "Hello Ada" and pr.version == 1)
    try:
        nb.render_prompt("greet", {}); check("missing var raises", False)
    except NovaBaseError as e:
        check("missing prompt variable raises NovaBaseError 400", e.status == 400 and "name" in e.message)
    c = nb.chat([{"role": "user", "content": "hi"}], provider="mock")
    check("chat via proxy", c.text == "hi" and c.usage.prompt_tokens == 10)
    key = nb._req("POST", "/api/novabase/keys", json_body={"name": "py", "scopes": "ai"})["key"]

with NovaBase(URL, api_key=key) as k:
    check("api key client can chat", k.chat([{"role": "user", "content": "hi"}], provider="mock").text == "hi")
    try:
        k.render_prompt("greet", {"name": "x"}); check("key without prompts scope refused", False)
    except NovaBaseError as e:
        check("key without prompts scope refused (403)", e.status == 403)

async def amain():
    async with AsyncNovaBase(URL) as a:
        await a.auth_with_password("_superusers", ADMIN, PW)
        rec = await a.create("posts", {"title": "async", "author": "az"})
        check("async create", rec.title == "async")
        res = await asyncio.gather(*[a.get("posts", rec.id) for _ in range(5)])
        check("async concurrent get x5", all(x.id == rec.id for x in res))
        check("async list_all", len(await a.list_all("posts")) >= 7)
        check("async chat", (await a.chat([{"role": "user", "content": "hi"}], provider="mock")).text == "hi")
        try:
            await a.get("posts", "nonexistent1234"); check("async error", False)
        except NovaBaseError as e:
            check("async raises NovaBaseError 404", e.status == 404)
        await a.delete("posts", rec.id)
asyncio.run(amain())
print(f"{ok} checks passed")
