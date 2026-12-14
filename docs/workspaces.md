# Teams and workspaces

Use **Studio → Workspaces** or provision a workspace through its API. Choose an
existing app account as owner by supplying its auth collection ID and record
ID. Provisioning is platform-admin only by default. To allow any authenticated
app account to provision its own workspace, opt in on the server with
`NOVABASE_WORKSPACE_SELF_CREATE=1`. An instance has up to 250 workspaces.

A workspace's JSON documents and private files are a separate tenant store.
Regular pocketbase-style collections, realtime, search and offline-sync
endpoints do **not** automatically acquire tenancy. Store tenant content in
this workspace API, or separately design and test access rules for your normal
collections. Platform superusers can administer all workspaces and read data.

| Role | Permissions |
| --- | --- |
| Viewer | List and read documents or download private files |
| Editor | Viewer permissions, plus create, edit and delete documents and files |
| Admin | Editor permissions, plus rename, manage viewer/editor members and invite them |
| Owner | Admin permissions, plus manage admins and ownership, and delete the workspace |

A workspace may have multiple owners, but you cannot remove or demote the last
owner through the workspace API. If the underlying auth owner account is
removed, only the platform superuser can appoint an owner to an ownerless
workspace; until then, regular users cannot read or write its data. Each
principal is scoped by both collection and record ID. Privileges are checked
against SQLite on every request. Revoking access does not erase downloaded
copies from a member's device.

Invite an existing app account by collection ID and record ID. The generated
code is visible once and can be shared privately. It is bound to that account,
expires, cannot elevate an existing role, and can be revoked before use. Only
a SHA-256 digest is stored. Send the code to the API in a JSON body, not URL
query strings. No email or other service is required.

All routes below require a NovaBase auth token. Substitute the actual workspace
ID for `{w}`. Nonmembers receive 404 for an otherwise valid workspace URL.

| Method | Path under `/api/novabase/workspaces` | Body or response |
| --- | --- | --- |
| GET/POST | `/` | List workspaces; or create with `{name,authCollection,account}` |
| GET/PATCH/DELETE | `/{w}` | Read; rename with `{name}`; or delete workspace and its data |
| GET | `/{w}/members` | List team principals and roles |
| PATCH/DELETE | `/{w}/members/{auth}/{account}` | Set `{role}` or revoke access |
| GET/POST | `/{w}/invites` | List active invites without codes; or create with `{authCollection,account,role,hours}` |
| DELETE | `/{w}/invites/{invite}` | Cancel a pending invitation |
| POST | `/join` | Redeem `{code}` as the named account |
| GET/POST | `/{w}/documents` | Page metadata; or create with `{key,body}` |
| GET/PATCH/DELETE | `/{w}/documents/{id}` | Read; edit `{key,body,revision}`; or delete with `If-Match: revision` |
| GET/POST | `/{w}/files` | Page metadata; or upload binary `application/octet-stream` with URL-encoded file name in `X-NovaBase-File-Name` |
| GET/DELETE | `/{w}/files/{id}` | Download as a private attachment; or delete |

Lists return up to 50 file or document entries. Use the supplied `nextCursor`
as `?after=...` on the next request. Each workspace supports 250 members,
1,000 documents with JSON values up to 64 KiB, and 100 files up to 1 MiB each
and 25 MiB total. Documents require a current revision for edits and deletions;
a stale revision returns 409. Files have opaque IDs, require authorization on
every download and are never served inline. App notifications and normal
collection realtime subscriptions are not workspace feeds.
