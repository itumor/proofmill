"""Opens every page of a static site in a real browser, without a network.

A finding is a script error, an error on the console, a file of the site that is missing, or a
file from another host: it cannot be tested here, and a person should know about it.
Scripts in .proofmill/browser/*.py come from the base commit. Each defines check(page, url).
Journeys in .proofmill/browser/*.json come from there too. One runs when the change touches a file
that it lists, also when that is no page: this check runs for every change of a repo that has an
HTML file, because "when" in pack.yaml looks at all files of the repo and not only at changed ones.
Only the steps of a journey give findings; a start page that does not open is "skipped".
"""
import functools, http.server, json, pathlib, re, runpy, sys, threading, urllib.parse
from playwright.sync_api import Error, TimeoutError, expect, sync_playwright

root = pathlib.Path(".").resolve()
MOST = 100
changed = {n.removeprefix("./") for n in pathlib.Path(".proofmill-run/files0").read_text().split("\0")}
pages = [p for p in root.rglob("*.html") if not {"node_modules", ".proofmill-run"} & set(p.relative_to(root).parts)]
pages.sort(key=lambda p: (p.relative_to(root).as_posix() not in changed, p))
more, pages = pages[MOST:], pages[:MOST]
# Built files are served from their own folder, everything else from the root.
sites = [d for d in (root / "dist", root / "public", root / "build") if d.is_dir()]
found = set()
skipped = [f"{len(more)} pages were not opened, the limit is {MOST}"] if more else []

class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass

class Strict(Quiet):
    def list_directory(self, path):  # a folder without an index.html is no page of the site
        self.send_error(404)

def serve(folder, handler=Quiet):
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), functools.partial(handler, directory=str(folder)))
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return f"http://127.0.0.1:{server.server_port}/"

urls = {folder: serve(folder) for folder in [root, *sites]}

# The same rules as in packs/journey.go.
STEPS = ("go to", "click", "fill", "expect text")
WAIT = 5000

def text(v):
    return isinstance(v, str) and v.strip() != ""

def on_site(v):
    return text(v) and re.fullmatch(r"/([^/\\\x00-\x1f\x7f][^\\\x00-\x1f\x7f]*)?", v) is not None

def read_journey(file):
    j = json.loads(file.read_text(encoding="utf-8"))
    if not isinstance(j, dict):
        raise ValueError("it is not an object")
    if unknown := sorted(j.keys() - {"name", "files", "start", "steps"}):
        raise ValueError(f"unknown field {json.dumps(unknown[0])}")
    if not isinstance(j.get("name"), str) or not re.fullmatch("[a-z0-9][a-z0-9-]*", j["name"]):
        raise ValueError("name needs small letters, digits and hyphens")
    files = j.get("files")
    if not isinstance(files, list) or not files:
        raise ValueError("files is empty")
    for f in files:
        if not text(f) or f.startswith(("/", "./")) or f.endswith("/") or "*" in f:
            raise ValueError("files needs whole paths from the root of the repo, without a pattern")
    if not on_site(j.get("start")):
        raise ValueError("start is not a path on the site, such as /login.html")
    if not isinstance(j.get("steps"), list) or not j["steps"]:
        raise ValueError("steps is empty")
    for i, step in enumerate(j["steps"], 1):
        if not isinstance(step, dict):
            raise ValueError(f"step {i} is not an object")
        if unknown := sorted(step.keys() - {*STEPS, "with"}):
            raise ValueError(f"step {i}: unknown step kind {json.dumps(unknown[0])}")
        kinds = [k for k in STEPS if k in step]
        if len(kinds) != 1:
            raise ValueError(f"step {i} needs one step kind")
        if not text(step[kinds[0]]):
            raise ValueError(f"step {i}: {kinds[0]} needs a text")
        if kinds[0] == "go to" and not on_site(step["go to"]):
            raise ValueError(f"step {i}: go to needs a path on the site, such as /login.html")
        if (kinds[0] == "fill") != ("with" in step) or not isinstance(step.get("with", ""), str):
            raise ValueError(f"step {i}: fill needs a text in with, and no other step has it")
    return j

def removed():
    """The files that the change removes. They are not in files0."""
    out, name = set(), b""
    for line in pathlib.Path(".proofmill-run/change.diff").read_bytes().split(b"\n"):
        if line.startswith(b"diff --git "):
            # Both names are equal, because git looks for no renames. It quotes unusual ones.
            name = line[len(b"diff --git "):]
            name = name[:len(name) // 2]
            if name.startswith(b'"'):
                name = name[1:-1].decode("unicode_escape").encode("latin-1")
        elif line.startswith(b"deleted file mode "):  # a line of a file has a mark in front
            out.add(name.removeprefix(b"a/").decode(errors="replace"))
    return out

def reason(e, base):
    lines = str(e).replace(base, "/").strip().splitlines()
    return " ".join(lines[0].split())[:200] if lines else type(e).__name__

def go(page, base, path):
    """Opens a page of the site and returns why that did not work."""
    try:
        r = page.goto(base + path[1:], wait_until="load", timeout=20000)
    except Error as e:
        return reason(e, base)
    return f"status {r.status}" if r and r.status >= 400 else ""

def do(page, base, kind, value, fill):
    """Runs one step and returns why it failed."""
    if kind == "go to":
        return go(page, base, value)
    try:
        if kind == "click":
            page.locator(value).click(timeout=WAIT)
        elif kind == "fill":
            page.locator(value).fill(fill, timeout=WAIT)
        else:  # what a person can read, so no hidden text
            expect(page.locator("body")).to_contain_text(value, use_inner_text=True, timeout=WAIT)
    except AssertionError:
        return "not found"
    except Error as e:
        return f"not possible within {WAIT // 1000} seconds" if isinstance(e, TimeoutError) else reason(e, base)
    return ""

def walk(page, base, j):
    if why := go(page, base, j["start"]):
        skipped.append(f"journey {j['name']}: start page {j['start']} could not be opened: {why}")
        return
    for i, step in enumerate(j["steps"], 1):
        kind = next(k for k in STEPS if k in step)
        if why := do(page, base, kind, step[kind], step.get("with")):
            # Without the query: it can hold what the journey filled in.
            at = urllib.parse.urlsplit(page.url).path if page.url.startswith(base) else "a page outside the site"
            found.add(f"journey {j['name']}: step {i} {kind} {json.dumps(step[kind], ensure_ascii=False)}: {why} ({at})")
            return  # the later steps need this one

journeys = []
for file in sorted((root / ".proofmill/browser").glob("*.json")):
    try:
        journeys.append(read_journey(file))
    except (OSError, ValueError) as e:
        skipped.append(f"{file.relative_to(root).as_posix()} is not a journey: {reason(e, '/')}")
if journeys:
    touched = changed | removed()
    journeys = [j for j in journeys if touched & set(j["files"])]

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
    if journeys:
        base = serve(next((d for d in sites if list(d.glob("*.html"))), root), Strict)
    for j in journeys:
        page = browser.new_page()
        walk(page, base, j)
        page.close()
    browser.close()

pathlib.Path(".proofmill-run/out/findings").write_text("".join(sorted(x + "\n" for x in found)))
if skipped:
    pathlib.Path(".proofmill-run/out/skipped").write_text("".join(x + "\n" for x in skipped))
print(f"{len(pages)} pages opened")
for j in journeys:
    print(f"journey {j['name']} was run")
sys.stdout.flush()
