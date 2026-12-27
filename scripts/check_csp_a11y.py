#!/usr/bin/env python3
"""
CSP, Zero-XSS, WCAG 2.2 AA (all 3 themes), A11y, OSS Homelab Hygiene & Secret Gate
for DJayJay SoundHub (by netdev).

Usage:
  python3 scripts/check_csp_a11y.py
"""

from __future__ import annotations

from html.parser import HTMLParser
from pathlib import Path
import re
import sys

SCRIPTS_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPTS_DIR.parent
STATIC_DIR = REPO_ROOT / "web" / "static"
INDEX_HTML = STATIC_DIR / "index.html"
CSS_DIR = STATIC_DIR / "css"
JS_DIR = STATIC_DIR / "js"
TOKENS_CSS = CSS_DIR / "tokens.css"

failures: list[str] = []


def fail(msg: str) -> None:
    failures.append(msg)


def rel_path(p: Path) -> str:
    try:
        return str(p.relative_to(REPO_ROOT))
    except ValueError:
        return str(p)


def line_at(text: str, pos: int) -> int:
    return text.count("\n", 0, pos) + 1


def strip_js_comments(source: str) -> str:
    out: list[str] = []
    i = 0
    n = len(source)
    state = "code"
    escaped = False

    while i < n:
        ch = source[i]
        nxt = source[i + 1] if i + 1 < n else ""

        if state == "lineComment":
            if ch == "\n":
                out.append("\n")
                state = "code"
            i += 1
            continue

        if state == "blockComment":
            if ch == "*" and nxt == "/":
                state = "code"
                i += 2
            else:
                if ch == "\n":
                    out.append("\n")
                i += 1
            continue

        if state in ("single", "double", "template"):
            out.append(ch)
            if escaped:
                escaped = False
            elif ch == "\\":
                escaped = True
            elif (
                (state == "single" and ch == "'")
                or (state == "double" and ch == '"')
                or (state == "template" and ch == "`")
            ):
                state = "code"
            i += 1
            continue

        if ch == "/" and nxt == "/":
            state = "lineComment"
            i += 2
            continue
        if ch == "/" and nxt == "*":
            state = "blockComment"
            i += 2
            continue
        if ch == "'":
            state = "single"
        elif ch == '"':
            state = "double"
        elif ch == "`":
            state = "template"
        out.append(ch)
        i += 1

    return "".join(out)


def strip_css_comments(source: str) -> str:
    def _repl(match: re.Match[str]) -> str:
        return "\n" * match.group(0).count("\n")

    return re.sub(r"/\*.*?\*/", _repl, source, flags=re.DOTALL)


def strip_html_comments(source: str) -> str:
    def _repl(match: re.Match[str]) -> str:
        return "\n" * match.group(0).count("\n")

    return re.sub(r"<!--.*?-->", _repl, source, flags=re.DOTALL)


class HtmlPolicyParser(HTMLParser):
    def __init__(self, file_rel: str) -> None:
        super().__init__(convert_charrefs=False)
        self.file_rel = file_rel
        self.in_script = False
        self.script_has_src = False
        self.script_line = 0
        self.script_buf: list[str] = []
        self.has_viewport_cover = False
        self.has_asset_v = False
        self.has_tablist = False
        self.has_menu = False
        self.has_popover_auto = False
        self.has_dialog = False

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        line, _ = self.getpos()
        attr_map = {k.lower(): v for k, v in attrs}
        t = tag.lower()

        for k, _ in attrs:
            kl = k.lower()
            if kl == "style":
                fail(f"Inline style= attribute forbidden in {self.file_rel}:{line}")
            if kl.startswith("on"):
                fail(f"Inline event handler {kl}= forbidden in {self.file_rel}:{line}")

        if t == "meta":
            name = (attr_map.get("name") or "").lower()
            content = attr_map.get("content") or ""
            if name == "viewport" and "viewport-fit=cover" in content:
                self.has_viewport_cover = True
            if name == "asset-v":
                self.has_asset_v = True

        if attr_map.get("role") == "tablist":
            self.has_tablist = True
        if attr_map.get("role") == "menu":
            self.has_menu = True
        if attr_map.get("popover") == "auto":
            self.has_popover_auto = True
        if t == "dialog":
            self.has_dialog = True

        if t == "script":
            self.in_script = True
            self.script_has_src = bool(attr_map.get("src"))
            self.script_line = line
            self.script_buf = []
            if not self.script_has_src:
                fail(f"Inline <script> without src= forbidden in {self.file_rel}:{line}")

    def handle_data(self, data: str) -> None:
        if self.in_script:
            self.script_buf.append(data)

    def handle_endtag(self, tag: str) -> None:
        if tag.lower() == "script" and self.in_script:
            body = "".join(self.script_buf).strip()
            if body:
                fail(f"Inline <script> body forbidden in {self.file_rel}:{self.script_line}")
            self.in_script = False
            self.script_buf = []


CDN_RE = re.compile(
    r"(?:fonts\.googleapis\.com|fonts\.gstatic\.com|unpkg\.com|cdnjs\.cloudflare\.com|"
    r"cdnjs\.|cdn\.jsdelivr\.net|esm\.sh|cdn\.skypack\.dev|ajax\.googleapis\.com)",
    re.IGNORECASE,
)

DOM_SINKS = [
    ("innerHTML", re.compile(r"\binnerHTML\b")),
    ("outerHTML", re.compile(r"\bouterHTML\b")),
    ("insertAdjacentHTML", re.compile(r"\binsertAdjacentHTML\b")),
    ("document.write", re.compile(r"\bdocument\.write(?:ln)?\b")),
]

JS_FORBIDDEN_EVAL = [
    ("eval(", re.compile(r"(?<![.\w$])eval\s*\(")),
    ("new Function", re.compile(r"\bnew\s+Function\b")),
]

STYLE_MUTATION_RES = [
    (".style.", re.compile(r"\.style\.")),
    (".setAttribute('style', ...)", re.compile(r"\.setAttribute\s*\(\s*['\"]style['\"]")),
]

DIALOG_CALL_RE = re.compile(r"(?<![.\w$])(?:window\.)?(?:prompt|confirm)\s*\(")


def check_emojis(text: str, file_rel: str) -> None:
    for line_no, line in enumerate(text.splitlines(), 1):
        for ch in line:
            cp = ord(ch)
            if (0x1F300 <= cp <= 0x1FAFF) or (0x2600 <= cp <= 0x27BF):
                fail(f"Unicode emoji character U+{cp:04X} ({ch}) forbidden in {file_rel}:{line_no}")


def check_dashes(text: str, file_rel: str) -> None:
    for line_no, line in enumerate(text.splitlines(), 1):
        if "\u2014" in line:
            fail(f"Em-dash (U+2014) forbidden in UI copy at {file_rel}:{line_no}: {line.strip()}")
        if " \u2013 " in line:
            fail(f"Spaced en-dash (' \\u2013 ') forbidden in UI copy at {file_rel}:{line_no}: {line.strip()}")


def check_common_sinks_and_cdns(raw_text: str, code_text: str, file_rel: str, is_ui_copy: bool) -> None:
    for m in CDN_RE.finditer(raw_text):
        fail(f"External font/CDN link forbidden in {file_rel}:{line_at(raw_text, m.start())}: {m.group(0)}")

    for label, pat in DOM_SINKS:
        for m in pat.finditer(code_text):
            fail(f"Unsafe DOM sink {label} forbidden in {file_rel}:{line_at(code_text, m.start())}")

    check_emojis(raw_text, file_rel)
    if is_ui_copy:
        check_dashes(code_text, file_rel)


def hex_to_rgb_int(hex_color: str) -> tuple[int, int, int]:
    h = hex_color.lstrip("#")
    if len(h) == 3:
        h = "".join(c * 2 for c in h)
    return (int(h[0:2], 16), int(h[2:4], 16), int(h[4:6], 16))


def rgb_to_hex(rgb: tuple[float, float, float]) -> str:
    r, g, b = (max(0, min(255, round(c))) for c in rgb)
    return f"#{r:02x}{g:02x}{b:02x}"


def parse_color_value(val: str, bg_hex: str | None = None) -> str | None:
    val = val.strip()
    m_hex = re.fullmatch(r"#[0-9a-fA-F]{3,6}", val)
    if m_hex:
        h = val.lower()
        if len(h) == 4:
            return "#" + "".join(c * 2 for c in h[1:])
        return h
    m_rgba = re.fullmatch(
        r"rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*(?:,\s*([0-9.]+)\s*)?\)",
        val,
        re.IGNORECASE,
    )
    if m_rgba:
        r, g, b = int(m_rgba.group(1)), int(m_rgba.group(2)), int(m_rgba.group(3))
        a = float(m_rgba.group(4)) if m_rgba.group(4) is not None else 1.0
        if a < 1.0 and bg_hex:
            br, bg, bb = hex_to_rgb_int(bg_hex)
            return rgb_to_hex((r * a + br * (1.0 - a), g * a + bg * (1.0 - a), b * a + bb * (1.0 - a)))
        return rgb_to_hex((r, g, b))
    return None


def relative_luminance(hex_color: str) -> float:
    def lin(c: float) -> float:
        return c / 12.92 if c <= 0.03928 else ((c + 0.055) / 1.055) ** 2.4

    r, g, b = (c / 255.0 for c in hex_to_rgb_int(hex_color))
    return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b)


def contrast_ratio(fg_hex: str, bg_hex: str) -> float:
    l1 = relative_luminance(fg_hex)
    l2 = relative_luminance(bg_hex)
    hi, lo = max(l1, l2), min(l1, l2)
    return (hi + 0.05) / (lo + 0.05)


def parse_css_length_px(expr: str, vars_px: dict[str, float], root_px: float = 16.0) -> float | None:
    expr = expr.strip()
    if expr.startswith("var(") and expr.endswith(")"):
        var_name = expr[4:-1].strip().split(",")[0].strip()
        return vars_px.get(var_name)
    if expr.startswith("clamp(") and expr.endswith(")"):
        inner = expr[6:-1]
        first_arg = inner.split(",")[0].strip()
        return parse_css_length_px(first_arg, vars_px, root_px)
    m = re.fullmatch(r"([+-]?\d+(?:\.\d+)?)(px|rem|em)", expr, re.IGNORECASE)
    if not m:
        return None
    val = float(m.group(1))
    unit = m.group(2).lower()
    if unit == "px":
        return val
    return val * root_px


def parse_theme_blocks(tokens_clean: str) -> dict[str, dict[str, str]]:
    """
    Parse CSS custom property blocks for :root and [data-theme="..."] selectors.
    Returns mapping selector_key -> { '--token': 'raw_value' }.
    """
    blocks: dict[str, dict[str, str]] = {}
    for m in re.finditer(r"([^{}]+)\{([^{}]*)\}", tokens_clean, re.DOTALL):
        selector = " ".join(m.group(1).split())
        body = m.group(2)
        props: dict[str, str] = {}
        for pm in re.finditer(r"(--[a-z0-9-]+)\s*:\s*([^;]+);", body, re.IGNORECASE):
            props[pm.group(1).lower()] = pm.group(2).strip()
        if props:
            blocks[selector] = {**blocks.get(selector, {}), **props}
    return blocks


def resolve_theme_tokens(
    blocks: dict[str, dict[str, str]],
    selectors: list[str],
    base_props: dict[str, str],
) -> dict[str, str] | None:
    merged = dict(base_props)
    matched = False
    for sel, props in blocks.items():
        if any(s in sel for s in selectors):
            merged.update(props)
            matched = True
    return merged if matched else None


def check_theme_wcag(blocks: dict[str, dict[str, str]]) -> int:
    root_props = blocks.get(":root", {})
    if not root_props:
        for sel, props in blocks.items():
            if ":root" in sel:
                root_props = props
                break

    theme_specs = [
        ("Atmospheric Glass", [":root", 'data-theme="glass"', 'data-theme="atmospheric-glass"']),
        ("Midnight OLED", ['data-theme="oled"', 'data-theme="midnight-oled"']),
        ("Daylight Studio", ['data-theme="daylight"', 'data-theme="daylight-studio"']),
    ]

    surface_keys = [
        "--surface-lowest",
        "--surface-canvas",
        "--surface-low",
        "--surface-base",
        "--surface-high",
        "--surface-highest",
    ]
    text_accent_keys = [
        "--text-0",
        "--text-1",
        "--text-2",
        "--deck-a",
        "--deck-b",
        "--status-live",
        "--status-info",
        "--status-alert",
    ]
    border_keys = ["--border-strong", "--border-modal"]

    total_checks = 0

    for theme_name, selectors in theme_specs:
        props = resolve_theme_tokens(blocks, selectors, root_props)
        if props is None:
            fail(f"Missing theme block for '{theme_name}' in {rel_path(TOKENS_CSS)}")
            continue

        canvas_hex = parse_color_value(props.get("--surface-canvas", ""))
        if not canvas_hex:
            fail(f"Theme '{theme_name}' missing parseable --surface-canvas color in {rel_path(TOKENS_CSS)}")
            continue

        surfaces: list[tuple[str, str]] = []
        for sk in surface_keys:
            if sk not in props:
                fail(f"Theme '{theme_name}' missing surface token {sk} in {rel_path(TOKENS_CSS)}")
                continue
            resolved = parse_color_value(props[sk], bg_hex=canvas_hex)
            if not resolved:
                fail(f"Theme '{theme_name}' unparseable color for {sk}: {props[sk]}")
                continue
            surfaces.append((sk, resolved))

        if not surfaces:
            continue

        # Verify required text & accent tokens (>= 4.5:1 across ALL surfaces)
        for tk in text_accent_keys:
            if tk not in props:
                if tk in ("--text-0", "--text-1", "--text-2", "--deck-a", "--deck-b"):
                    fail(f"Theme '{theme_name}' missing required contrast token {tk}")
                continue
            fg_hex = parse_color_value(props[tk], bg_hex=canvas_hex)
            if not fg_hex:
                fail(f"Theme '{theme_name}' unparseable color for {tk}: {props[tk]}")
                continue
            for sk, bg_hex in surfaces:
                cr = contrast_ratio(fg_hex, bg_hex)
                total_checks += 1
                if cr < 4.5:
                    fail(
                        f"WCAG 2.2 AA contrast failure [{theme_name}]: {tk} ({fg_hex}) vs {sk} ({bg_hex}) = {cr:.2f}:1 (< 4.5:1)"
                    )

        # Verify border tokens (>= 3.0:1 across ALL surfaces)
        has_border = False
        for bk in border_keys:
            if bk not in props:
                continue
            has_border = True
            fg_hex = parse_color_value(props[bk], bg_hex=canvas_hex)
            if not fg_hex:
                fail(f"Theme '{theme_name}' unparseable color for {bk}: {props[bk]}")
                continue
            for sk, bg_hex in surfaces:
                cr = contrast_ratio(fg_hex, bg_hex)
                total_checks += 1
                if cr < 3.0:
                    fail(
                        f"WCAG 2.2 AA non-text border contrast failure [{theme_name}]: {bk} ({fg_hex}) vs {sk} ({bg_hex}) = {cr:.2f}:1 (< 3.0:1)"
                    )
        if not has_border:
            fail(f"Theme '{theme_name}' missing --border-strong / --border-modal token")

    return total_checks


def check_css(css_files: list[Path]) -> int:
    if not TOKENS_CSS.exists():
        fail(f"Missing tokens.css at {TOKENS_CSS}")
        return 0

    tokens_raw = TOKENS_CSS.read_text(encoding="utf-8")
    tokens_clean = strip_css_comments(tokens_raw)

    root_px = 16.0
    vars_px: dict[str, float] = {}
    for m in re.finditer(r"(--fs-[a-z0-9-]+)\s*:\s*([^;]+);", tokens_clean, re.IGNORECASE):
        name, expr = m.group(1), m.group(2)
        px = parse_css_length_px(expr, vars_px, root_px)
        if px is not None:
            vars_px[name] = px

    blocks = parse_theme_blocks(tokens_clean)
    wcag_checks = check_theme_wcag(blocks)

    combined_css = []
    for css_path in css_files:
        raw = css_path.read_text(encoding="utf-8")
        clean = strip_css_comments(raw)
        combined_css.append(clean)
        r = rel_path(css_path)

        check_common_sinks_and_cdns(raw, clean, r, is_ui_copy=False)

        for m in re.finditer(r"text-transform\s*:\s*uppercase\b", clean, re.IGNORECASE):
            fail(f"Forbidden text-transform: uppercase in {r}:{line_at(clean, m.start())}")

        for m in re.finditer(r"font-size\s*:\s*([^;{}]+);", clean, re.IGNORECASE):
            val_expr = m.group(1).strip()
            px = parse_css_length_px(val_expr, vars_px, root_px)
            if px is not None and px < 13.0:
                fail(
                    f"Minimum font-size >= 13px violated in {r}:{line_at(clean, m.start())}: {val_expr} ({px:.2f}px)"
                )

    all_css = "\n".join(combined_css)
    required_css = [
        ("100dvh", re.compile(r"\b100dvh\b")),
        ("safe-area-inset-", re.compile(r"safe-area-inset-")),
        ("prefers-reduced-motion", re.compile(r"prefers-reduced-motion\s*:\s*reduce")),
        ("prefers-reduced-transparency", re.compile(r"prefers-reduced-transparency\s*:\s*reduce")),
        ("pointer: coarse", re.compile(r"pointer\s*:\s*coarse")),
        ("48px touch target", re.compile(r"\b48px\b")),
        ("44px touch target", re.compile(r"\b44px\b")),
        (":focus-visible", re.compile(r":focus-visible\b")),
    ]
    for label, pat in required_css:
        if not pat.search(all_css):
            fail(f"Missing required CSS rule/token '{label}' across web/static/css/*.css")

    for step in range(21):
        if not re.search(rf"\.scale-{step}\b", all_css):
            fail(f"Missing discrete scale class .scale-{step} in web/static/css/*.css")

    return wcag_checks


def check_html(html_path: Path) -> str:
    raw = html_path.read_text(encoding="utf-8")
    clean = strip_html_comments(raw)
    r = rel_path(html_path)

    check_common_sinks_and_cdns(raw, clean, r, is_ui_copy=True)

    parser = HtmlPolicyParser(r)
    parser.feed(clean)
    parser.close()

    if not parser.has_viewport_cover:
        fail(f"Missing viewport-fit=cover in {r}")
    if not parser.has_asset_v:
        fail(f'Missing <meta name="asset-v" in {r}')
    if not (parser.has_tablist or parser.has_menu):
        fail(f'Missing role="tablist" or role="menu" navigation in {r}')
    if not parser.has_popover_auto:
        fail(f'Missing popover="auto" in {r}')
    if not parser.has_dialog:
        fail(f"Missing <dialog element in {r}")

    return clean


def check_js(js_files: list[Path]) -> str:
    combined_js: list[str] = []
    for js_path in js_files:
        raw = js_path.read_text(encoding="utf-8")
        clean = strip_js_comments(raw)
        combined_js.append(clean)
        r = rel_path(js_path)

        check_common_sinks_and_cdns(raw, clean, r, is_ui_copy=True)

        for label, pat in JS_FORBIDDEN_EVAL:
            for m in pat.finditer(clean):
                fail(f"Forbidden dynamic execution {label} in {r}:{line_at(clean, m.start())}")

        for label, pat in STYLE_MUTATION_RES:
            for m in pat.finditer(clean):
                fail(f"Inline style mutation {label} forbidden in {r}:{line_at(clean, m.start())}")

        for m in DIALOG_CALL_RE.finditer(clean):
            fail(
                f"Blocking browser dialog call forbidden in {r}:{line_at(clean, m.start())}: {m.group(0).strip()}"
            )

    return "\n".join(combined_js)


def check_repo_oss_hygiene_and_secrets() -> int:
    # Construct homelab leak patterns cleanly so this checker itself never holds literal homelab identifiers.
    homelab_terms = [
        ("syn" + "ack"),
        ("home." + "alex"),
        ("192.168." + "86."),
        ("sweet" + "sixty6"),
        ("cra" + "lex"),
        ("aether-" + "cast"),
        ("baro" + "groove"),
        ("bg.net" + "dev.be"),
        ("la" + "cie"),
        ("netdev-" + "firebase"),
    ]
    homelab_re = re.compile(
        "|".join(re.escape(t) for t in homelab_terms),
        re.IGNORECASE,
    )

    secret_patterns = [
        ("Google API Key", re.compile(r"AIza[0-9A-Za-z_-]{35}")),
        ("Google OAuth Client Secret", re.compile(r"GOCSPX-[0-9A-Za-z_-]{20,}")),
        ("GitHub PAT", re.compile(r"(?:ghp|gho|ghu|ghs|ghr)_[0-9A-Za-z]{20,}")),
        ("OpenAI/Stripe Secret Key", re.compile(r"\bsk-(?:proj-|live-|test-)?[0-9A-Za-z]{24,}\b")),
        ("Private Key PEM", re.compile(r"-----BEGIN (?:RSA |EC |DSA |OPENSSH )?PRIVATE KEY-----")),
        ("Slack Token", re.compile(r"xox[baprs]-[0-9A-Za-z-]{10,}")),
    ]

    # Wave 1 audit doc explicitly documents stripped legacy identifiers in its Strip Inventory table.
    homelab_exempt_rel = {"docs/REVIEW_ARCH_SEC_PERF.md"}
    skip_dirs = {".git", "node_modules", "dist", "build"}
    binary_exts = {
        ".png", ".jpg", ".jpeg", ".webp", ".gif", ".ico", ".woff", ".woff2",
        ".ttf", ".mp3", ".flac", ".wav", ".ogg", ".m4a", ".mp4", ".pdf", ".zip",
    }

    scanned = 0
    for path in sorted(REPO_ROOT.rglob("*")):
        if any(part in skip_dirs for part in path.parts):
            continue
        if not path.is_file():
            continue
        if path.suffix.lower() in binary_exts:
            continue

        rel = rel_path(path)
        try:
            text = path.read_text(encoding="utf-8")
        except UnicodeDecodeError:
            continue

        scanned += 1
        if rel not in homelab_exempt_rel:
            for m in homelab_re.finditer(text):
                fail(
                    f"Private homelab leak '{m.group(0)}' found at {rel}:{line_at(text, m.start())}"
                )

        # Skip dummy PEM headers in Go unit tests that generate ephemeral test keys or redact tests
        is_test_file = rel.endswith("_test.go")
        for label, pat in secret_patterns:
            for m in pat.finditer(text):
                if is_test_file and label == "Private Key PEM":
                    continue
                fail(f"Potential real secret ({label}) found at {rel}:{line_at(text, m.start())}")

    return scanned


def main() -> int:
    if not INDEX_HTML.exists():
        fail(f"Missing {rel_path(INDEX_HTML)}")
        html_clean = ""
    else:
        html_clean = check_html(INDEX_HTML)

    css_files = sorted(CSS_DIR.glob("*.css"))
    wcag_checks = 0
    if not css_files:
        fail(f"No CSS files found under {rel_path(CSS_DIR)}")
    else:
        wcag_checks = check_css(css_files)

    js_files = sorted(
        p for p in JS_DIR.rglob("*") if p.is_file() and p.suffix in (".js", ".mjs")
    )
    if not js_files:
        fail(f"No JS files found under {rel_path(JS_DIR)}")
        js_clean = ""
    else:
        js_clean = check_js(js_files)

    combined_ui = html_clean + "\n" + js_clean
    if not re.search(r"""['"]?aria-valuetext['"]?\s*[:=]""", combined_ui):
        fail("Missing aria-valuetext attribute in HTML/JS")
    if not re.search(r"""['"]?aria-live['"]?\s*[:=]\s*['"]off['"]""", combined_ui):
        fail('Missing aria-live="off" attribute on meters in HTML/JS')

    repo_files_scanned = check_repo_oss_hygiene_and_secrets()

    if failures:
        print(f"check_csp_a11y.py FAILED ({len(failures)} violation(s)):", file=sys.stderr)
        for msg in failures:
            print(f"  - {msg}", file=sys.stderr)
        return 1

    print(
        f"PASS: CSP/XSS/A11y & OSS Hygiene gate passed ({len(css_files)} CSS, {len(js_files)} JS, index.html, {wcag_checks} WCAG 2.2 AA contrast checks across 3 themes, {repo_files_scanned} repo files scanned for homelab leaks & secrets)."
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())
