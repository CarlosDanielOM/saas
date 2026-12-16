#!/usr/bin/env python3
"""Build the DimaFX zip to upload to Twitch (Extensions console -> Files -> Upload Version Assets).

Twitch hosts these files on its CDN under a strict CSP, so the script refuses to package anything that would break
there: inline <script> blocks, inline event-handler attributes or javascript: links, a missing or late Twitch helper,
scripts or stylesheets from origins the CSP blocks, eval-style code, files referenced but not packaged, or an API
address other than the production extension backend (HOSTED_API, dimafx-server's /v1 routes, no /api prefix).

Usage: python3 ops/dimafx-hosted-zip.py [--source dimafx] [--out dimafx-hosted.zip]
"""
import argparse
import hashlib
import re
import sys
import zipfile
from pathlib import Path

FILES = ["panel.html", "mobile.html", "config.html", "panel.js", "config.js", "storefront.css", "assets/logo-mark-white.png"]
HELPER = "https://extension-files.twitch.tv/helper/v1/twitch-ext.min.js"
# Only the origin belongs in the console. The client adds the API path.
HOSTED_API = "https://dimafx.domdimabot.com/v1"
# Absolute origins the packaged files may name: the API above, Google Fonts (allowed by Twitch's CSP for styles and
# fonts) and domdimabot.com, which the config view opens in a new tab (navigation, not a fetch).
ALLOWED_ORIGINS = {"https://dimafx.domdimabot.com", "https://fonts.googleapis.com", "https://fonts.gstatic.com",
                   "https://extension-files.twitch.tv", "https://domdimabot.com"}
STYLE_ORIGINS = ("https://fonts.googleapis.com/",)
MAX_BYTES = 1_000_000  # Twitch guideline 3.2: mobile initial load from the CDN under 1 MB.


def local_refs(html: str) -> list[str]:
    """Relative src/href values in an HTML file, without query or fragment."""
    refs = []
    for value in re.findall(r"\b(?:src|href)=\"([^\"]+)\"", html, re.I):
        if re.match(r"^[a-z][a-z0-9+.-]*:|^//|^#", value, re.I):
            continue
        refs.append(re.split(r"[?#]", value, maxsplit=1)[0].lstrip("./"))
    return refs


def check(source: Path) -> list[str]:
    problems = []
    for name in FILES:
        if not (source / name).is_file():
            problems.append(f"missing {name}")
    texts = {n: (source / n).read_text(encoding="utf-8") for n in FILES if (source / n).is_file() and not n.endswith(".png")}
    for name, text in texts.items():
        if re.search(r"^(<<<<<<<|=======|>>>>>>>)( |$)", text, re.M):
            problems.append(f"{name}: unresolved merge conflict markers")
        if re.search(r"http://(?!www\.w3\.org/)", text):
            problems.append(f"{name}: plain http:// URL (Twitch serves over https; mixed content is blocked)")
        for origin in sorted(set(re.findall(r"https://[A-Za-z0-9.-]+", text)) - ALLOWED_ORIGINS):
            problems.append(f"{name}: names {origin}, which the hosted bundle may not reach")
        if re.search(r"javascript:", text, re.I):
            problems.append(f"{name}: javascript: URL (blocked by Twitch CSP)")
    for name in [n for n in FILES if n.endswith(".html")]:
        html = texts.get(name)
        if html is None:
            continue
        if re.search(r"<script(?![^>]*\bsrc=)[^>]*>", html, re.I):
            problems.append(f"{name}: inline <script> (blocked by Twitch CSP)")
        if re.search(r"\son[a-z]+\s*=", html, re.I):
            problems.append(f"{name}: inline event-handler attribute (blocked by Twitch CSP)")
        scripts = re.findall(r"<script[^>]*\bsrc=\"([^\"]+)\"", html, re.I)
        if not scripts or scripts[0] != HELPER:
            problems.append(f"{name}: the Twitch helper must be the first script (guideline 2.9)")
        for src in scripts[1:]:
            if re.match(r"^[a-z]+:|^//", src, re.I):
                problems.append(f"{name}: external script {src} (Twitch CSP only allows packaged scripts and the helper)")
        for href in re.findall(r"<link[^>]*rel=\"stylesheet\"[^>]*href=\"([^\"]+)\"", html, re.I):
            if re.match(r"^[a-z]+:|^//", href, re.I) and not href.startswith(STYLE_ORIGINS):
                problems.append(f"{name}: stylesheet {href} is blocked by Twitch CSP")
        for ref in local_refs(html):
            if ref and ref not in FILES:
                problems.append(f"{name}: references {ref}, which is not packaged")
    for name in [n for n in FILES if n.endswith(".js")]:
        js = texts.get(name)
        if js is None:
            continue
        if re.search(r"""\son[a-z]+=["'`]""", js):
            problems.append(f"{name}: renders an inline event-handler attribute")
        if re.search(r"\beval\s*\(|\bnew\s+Function\s*\(|setTimeout\(\s*[\"'`]", js):
            problems.append(f"{name}: eval-style code (blocked by Twitch CSP)")
    panel = texts.get("panel.js", "")
    if panel and f'const EBS_API = "{HOSTED_API}";' not in panel:
        problems.append(f"panel.js: hosted views must call {HOSTED_API} (const EBS_API)")
    if panel and re.search(r"domdimabot\.com/api\b", panel):
        problems.append("panel.js: the production extension backend has no /api prefix")
    total = sum((source / n).stat().st_size for n in FILES if (source / n).is_file())
    if total > MAX_BYTES:
        problems.append(f"package is {total} bytes, over the 1 MB mobile budget")
    return problems


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--source", default="dimafx")
    parser.add_argument("--out", default="dimafx-hosted.zip")
    parser.add_argument("--check", action="store_true", help="only run the checks, write no zip")
    args = parser.parse_args()
    source = Path(args.source)
    problems = check(source)
    if problems:
        print("Refusing to package:\n  " + "\n  ".join(problems), file=sys.stderr)
        return 1
    if args.check:
        print(f"{source}: ready to package ({', '.join(FILES)}); API {HOSTED_API}")
        return 0
    out = Path(args.out)
    with zipfile.ZipFile(out, "w", compression=zipfile.ZIP_DEFLATED) as archive:
        for name in FILES:
            info = zipfile.ZipInfo(name, date_time=(2026, 1, 1, 0, 0, 0))  # stable bytes for identical inputs
            info.compress_type = zipfile.ZIP_DEFLATED
            archive.writestr(info, (source / name).read_bytes())
    digest = hashlib.sha256(out.read_bytes()).hexdigest()
    print(f"{out} {out.stat().st_size} bytes sha256={digest}")
    print("Files: " + ", ".join(FILES))
    origin = HOSTED_API.removesuffix("/v1")
    print(f"Testing Base URI: {origin}/")
    print(f"Allowlist for URL Fetching Domains: {origin}")
    print(f"The client calls {HOSTED_API} automatically.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
