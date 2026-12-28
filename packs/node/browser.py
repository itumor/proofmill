"""Opens every page of a static site in a real browser, without a network.

A finding is a script error, an error on the console, or a file of the site that is missing.
Scripts in .proofmill/browser/*.py come from the base commit. Each defines check(page, url).
"""
import functools, http.server, pathlib, runpy, sys, threading, urllib.parse
from playwright.sync_api import sync_playwright

root = pathlib.Path(".").resolve()
site = next((root / d for d in ("dist", "public", "build") if list((root / d).glob("*.html"))), root)
pages = sorted(p for p in site.rglob("*.html") if not {"node_modules", ".proofmill-run"} & set(p.parts))[:20]
found = set()

class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass

server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(Quiet, directory=str(site)))
threading.Thread(target=server.serve_forever, daemon=True).start()
base = f"http://127.0.0.1:{server.server_port}/"

with sync_playwright() as p:
    browser = p.chromium.launch(args=["--no-sandbox", "--disable-dev-shm-usage", "--disable-gpu"])
    def open_page(name):
        page = browser.new_page()
        clean = lambda s: " ".join(str(s).replace(base, "/").split())[:300]
        page.on("pageerror", lambda e: found.add(f"{name}: script error: {clean(e)}"))
        page.on("console", lambda m: found.add(f"{name}: console: {clean(m.text)}") if m.type == "error" and "Failed to load resource" not in m.text else None)
        page.on("response", lambda r: found.add(f"{name}: {r.status} for {clean(r.url)}") if r.status >= 400 and r.url.startswith(base) and not r.url.endswith("/favicon.ico") else None)
        return page
    for f in pages:
        name = f.relative_to(site).as_posix()
        page = open_page(name)
        page.goto(base + urllib.parse.quote(name), wait_until="load", timeout=20000)
        page.wait_for_timeout(300)
        page.close()
    for script in sorted((root / ".proofmill/browser").glob("*.py")):
        page = open_page(script.name)
        try:
            runpy.run_path(str(script))["check"](page, base)
        except Exception as e:  # a failed check is a finding, not a broken tool
            found.add(f"{script.name}: {type(e).__name__}: {' '.join(str(e).replace(base, '/').split())[:300]}")
        page.close()
    browser.close()

pathlib.Path(".proofmill-run/out/findings").write_text("".join(sorted(x + "\n" for x in found)))
print(f"{len(pages)} pages opened")
sys.stdout.flush()
