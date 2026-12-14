---
name: ship
description: >
  Ship multi-file features via the autonomous `ship` coding agent CLI;
  falls back to in-session implementation if missing. USE for "/ship",
  "build this feature", substantial new feature spanning >1 session,
  multi-file implementation from scratch, or deploying a server process
  on hive. NOT for small edits (just do them) or refactors of existing
  code (use refine).
when_to_use: "deploy a hive app, run a job on hive"
user-invocable: true
---

# Ship

- Static page or product guide → [web.md](web.md)
- Knowledge hub → [hub.md](hub.md)
- Server process on hive → [app.md](app.md)
- Multi-file feature → [code.md](code.md)

Set the acceptance checks before you build. Work from source outside the
publish slot. Test the main user flow end to end before deployment and again
at the live URL. Share the URL after the live check passes.

For pages and hubs, use the public slot at `~/public_html/`. On gVisor,
where `/proc/gvisor/kernel_is_gvisor` exists, use `/var/lib/public_html/`.
