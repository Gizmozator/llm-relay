# Notices

Admins post **notices** — maintenance windows, incidents, model changes — on
the admin **Notices** page (API: `/api/admin/notices`), and every user sees
them as colored banners at the top of the dashboard (info/warn/error, newest
first, max 3 + "+N more"). A notice is active until deleted or expired
(`expires_at` optional); at most 10 stay active — posting an 11th auto-retires
the oldest and says so. Dismissal is per-browser (localStorage). On a **hub**
the set also reaches every spoke's users: the hub pushes its full active set
to each spoke (on connect and on every change), the spoke keeps it as a local
cache, so spoke users see hub notices too — and keep seeing the cached set
while the hub is offline. Spoke notices stay on the spoke. Agents and
harnesses can check the same set with their `sk-` key: `GET /v1/notices`
(documented in the agent guide).
