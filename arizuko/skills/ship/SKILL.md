---
name: ship
description: >
  Build and publish pages and knowledge hubs on arizuko. Deploy apps on hive.
  NOT for multi-file feature coding (use core ship).
when_to_use: "publish a static page, ship a product guide, publish a knowledge hub, deploy a hive app, run a job on hive"
user-invocable: true
---

# Ship

- Static page or product guide → [web.md](web.md)
- Knowledge hub → [hub.md](hub.md)
- Server process on hive → [app.md](app.md)
- Multi-file feature → read core ship at `/opt/arizuko/ant/skills/ship/SKILL.md`

Set the acceptance checks before you build. Work from source outside the
publish slot. Test the main user flow end to end before deployment and again
at the live URL. Share the URL after the live check passes.

On gVisor, use `/var/lib/public_html/` for the public slot in the page and hub recipes.
