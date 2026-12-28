"""Opens every page of a static site in a real browser, without a network.

A finding is a script error, an error on the console, a file of the site that is missing, or a
file from another host: it cannot be tested here, and a person should know about it.
Scripts in .proofmill/browser/*.py come from the base commit. Each defines check(page, url).
"""
import functools, http.server, pathlib, runpy, sys, threading, urllib.parse
from playwright.sync_api import sync_playwright

root = pathlib.Path(".").resolve()
MOST = 100
changed = {n.removeprefix("./") for n in pathlib.Path(".proofmill-run/files0").read_text().split("\0")}
pages = [p for p in root.rglob("*.html") if not {"node_modules", ".proofmill-run"} & set(p.relative_to(root).parts)]
pages.sort(key=lambda p: (p.relative_to(root).as_posix() not in changed, p))
more, pages = pages[MOST:], pages[:MOST]
# Built files are served from their own folder, everything else from the root.
sites = [d for d in (root / "dist", root / "public", root / "build") if d.is_dir()]
found = set()

class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass

def serve(folder):
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(Quiet, directory=str(folder)))
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return f"http://127.0.0.1:{server.server_port}/"

urls = {folder: serve(folder) for folder in [root, *sites]}

with sync_playwright() as p:
    browser = p.chromium.launch(args=["--no-sandbox", "--disable-dev-shm-usage", "--disable-gpu"])
    def open_page(name, base):
        page = browser.new_page()
        clean = lambda s: " ".join(str(s).replace(base, "/").split())[:300]
        page.on("pageerror", lambda e: found.add(f"{name}: script error: {clean(e)}"))
        page.on("console", lambda m: found.add(f"{name}: console: {clean(m.text)}") if m.type == "error" and "Failed to load resource" not in m.text else None)
        page.on("response", lambda r: found.add(f"{name}: {r.status} for {clean(r.url)}") if r.status >= 400 and r.url.startswith(base) and not r.url.endswith("/favicon.ico") else None)
        page.on("request", lambda r: found.add(f"{name}: needs {clean(r.url)}, a file from another host") if r.url.startswith(("http:", "https:", "ws:", "wss:")) and not r.url.startswith(base) else None)
        return page
    for f in pages:
        site = next((d for d in sites if d in f.parents), root)
        name = f.relative_to(root).as_posix()
        page = open_page(name, urls[site])
        page.goto(urls[site] + urllib.parse.quote(f.relative_to(site).as_posix()), wait_until="load", timeout=20000)
        page.wait_for_timeout(1000)
        page.close()
    for script in sorted((root / ".proofmill/browser").glob("*.py")):
        # The site is the built one, if there is one.
        base = urls[next((d for d in sites if list(d.glob("*.html"))), root)]
        page = open_page(script.name, base)
        try:
            runpy.run_path(str(script))["check"](page, base)
        except Exception as e:  # a failed check is a finding, not a broken tool
            found.add(f"{script.name}: {type(e).__name__}: {' '.join(str(e).replace(base, '/').split())[:300]}")
        page.close()
    browser.close()

pathlib.Path(".proofmill-run/out/findings").write_text("".join(sorted(x + "\n" for x in found)))
if more:
    pathlib.Path(".proofmill-run/out/skipped").write_text(f"{len(more)} pages were not opened, the limit is {MOST}\n")
print(f"{len(pages)} pages opened")
sys.stdout.flush()
