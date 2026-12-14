# Web

## Develop

Load core `web` for a static page or core `howto` for a product guide.
Check that the browser shows the requested heading and loads the site's
stylesheet. For a guide, check the product name and accent against
`~/BRANDING.md` when present.

## Test

Use core `web` to check that the page's links and assets load in a browser.

## Deploy

Use core `web` to publish to the public slot or core `howto` for its guide
slot. Check for HTTP 200 at the public URL.

## Keep

Use core `web` to check that the published URL still returns 200 after edits.
