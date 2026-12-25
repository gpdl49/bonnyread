#!/usr/bin/env python3
"""Project pinned Sonarr and Radarr NUnit parser tests into the Bonnyread corpus format.

This is a bounded, fail-closed recogniser, not a C# interpreter. It reads test
sources from git objects at an exact revision. For each direct inline
[TestCase(...)] row it matches every statement of the test method against a small
allowlist of assertion shapes. Each shape names a result property, and the
property maps to a corpus axis. A method with any statement outside the
allowlist has all its rows skipped, so input rewrites or unknown helpers can never
leak through. Assertions that are recognised but cannot be expressed exactly are
dropped, and those drops are counted. Rows are emitted only when at least one
axis survives. Generator rows (TestCaseSource) are expanded from a static
`object[]` field of literal rows and run through the same allowlist, plus a few
generator-only shapes: a `string.Format` local, a `foreach` over a literal char
array, and whole-quality assertions (Sonarr Quality.cs, Radarr Quality.cs). Each
generator row is emitted all-or-nothing and counted separately from the inline rows.
Path entries (ParsePath, ParseMoviePath) on an OS-agnostic path literal emit cases
with the `entry: path` hint; the literal is kept in its Windows form, where both
separators split components. Radarr's folder-mode entry, ParseMovieTitle(title, true),
emits cases with the `entry: folder` hint.

The extractor never reads or ports upstream parser code or expressions. It reads
test inputs and expected values, plus the enum and constant declarations needed to
name them (Sonarr Quality.cs and Episode.AIR_DATE_FORMAT, Radarr Resolution and Quality.cs).

Outputs: <out>/sonarr-tv.json and <out>/radarr-movie.json are private corpora;
never commit them. <out>/arr-manifest.json holds counts, reasons and hashes, and
<out>/arr-summary.md holds the same counts as Markdown. --provenance writes the
committable Provenance v1 manifest, which contains no fixture rows.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import re
import subprocess
import sys
from collections import Counter
from pathlib import Path

SCHEMA_VERSION = 1
TEST_DIR = "src/NzbDrone.Core.Test/ParserTests"
EXTRACTOR_PATH = "internal/releaseparser/eval/arr_export.py"

# License evidence was audited on 2026-12-14 (testdata/release-parser/arr-audit.md).
APPS = {
    "sonarr": dict(
        repository="https://github.com/Sonarr/Sonarr", kind="tv",
        revision="a8a82905e7cebad06a8414d84124cd13899abb89",
        corpus_id="sonarr-parsertests", corpus_file="sonarr-tv.json",
        license="GPL-3.0-or-later", license_path="LICENSE.md",
        evidence=("LICENSE.md", "COPYRIGHT.md", "README.md"),
        basis="COPYRIGHT.md grants GPL version 3 'or (at your option) any later version'; "
              "LICENSE.md is the GPLv3 text; the test directory has no file-level notice",
        entries={"Parser.Parser.ParseTitle": "episode"},
    ),
    "radarr": dict(
        repository="https://github.com/Radarr/Radarr", kind="movie",
        revision="c90668a520664ad0c91812cfee57c41928ad2148",
        corpus_id="radarr-parsertests", corpus_file="radarr-movie.json",
        license="GPL-3.0-only", license_path="LICENSE",
        evidence=("LICENSE", "README.md"),
        basis="LICENSE is the GPLv3 text and README.md says 'GNU GPL v3'; no 'or any later "
              "version' grant was found, so only version 3 is claimed; the test directory has no "
              "file-level notice",
        entries={"Parser.Parser.ParseMovieTitle": "movie"},
    ),
}
SHARED_ENTRIES = {
    "QualityParser.ParseQuality": "quality",
    "Parser.ReleaseGroupParser.ParseReleaseGroup": "group",
    "ReleaseGroupParser.ParseReleaseGroup": "group",
    "LanguageParser.ParseLanguages": "languages",
}
CONTEXT_ENTRIES = {"episode", "movie"}

# (entry kind, property path) -> (section, axis, shape). Other paths are dropped.
PROPERTIES = {
    ("episode", "SeriesTitle"): ("structure", "title", "string"),
    ("episode", "SeasonNumber"): ("structure", "seasons", "list"),  # Be(n) is the set {n}
    ("episode", "SeasonNumbers"): ("structure", "seasons", "list"),
    ("episode", "EpisodeNumbers"): ("structure", "episodes", "list"),
    ("episode", "AbsoluteEpisodeNumbers"): ("structure", "absolute_numbers", "list"),
    ("episode", "AirDate"): ("structure", "air_date", "string"),
    ("episode", "DailyPart"): ("structure", "air_date_part", "int"),
    ("episode", "FullSeason"): ("structure", "full_season", "bool"),
    ("episode", "IsMultiSeason"): ("structure", "multi_season", "bool"),
    ("episode", "IsPartialSeason"): ("structure", "partial_season", "bool"),
    ("episode", "IsPossibleSpecialEpisode"): ("structure", "possible_special", "bool"),
    ("episode", "Special"): ("structure", "special", "bool"),
    ("episode", "ReleaseGroup"): ("attributes", "group", "string"),
    ("episode", "ReleaseHash"): ("attributes", "hash", "string"),
    ("episode", "Languages"): ("attributes", "language", "languages"),
    ("episode", "SeriesTitleInfo.Year"): ("structure", "year", "year"),  # 0 when the title has none
    ("movie", "PrimaryMovieTitle"): ("structure", "title", "string"),
    ("movie", "Year"): ("structure", "year", "year"),
    ("movie", "Edition"): ("structure", "editions", "wrap"),
    ("movie", "TmdbId"): ("structure", "tmdb_id", "id"),
    ("movie", "ImdbId"): ("structure", "imdb_id", "string"),
    ("movie", "HardcodedSubs"): ("attributes", "hardcoded_subs", "subs"),
    ("movie", "ReleaseGroup"): ("attributes", "group", "string"),
    ("movie", "Languages"): ("attributes", "language", "languages"),
    ("quality", "Quality.Source"): ("attributes", "source", "source"),
    ("quality", "Quality.Resolution"): ("attributes", "resolution", "resolution"),
    ("quality", "Quality.Modifier"): ("attributes", "modifier", "modifier"),
    ("quality", "Revision.Real"): ("attributes", "revision", "revision:real"),
    ("quality", "Revision.Version"): ("attributes", "revision", "revision:version"),
    ("quality", "Revision.IsRepack"): ("attributes", "revision", "revision:is_repack"),
    ("group", ""): ("attributes", "group", "string"),
    ("languages", ""): ("attributes", "language", "languages"),
}
SONARR_SOURCES = {  # QualitySource member -> (source, modifier); our projection
    "Unknown": (None, None), "Television": ("hdtv", "none"), "TelevisionRaw": ("hdtv", "rawhd"),
    "Web": ("webdl", "none"), "WebRip": ("webrip", "none"), "DVD": ("dvd", "none"),
    "Bluray": ("bluray", "none"), "BlurayRaw": ("bluray", "remux"),
}
RADARR_SOURCES = {"UNKNOWN": None, "CAM": "cam", "TELESYNC": "telesync", "TELECINE": "telecine",
                  "WORKPRINT": "workprint", "DVD": "dvd", "TV": "hdtv", "WEBDL": "webdl",
                  "WEBRIP": "webrip", "BLURAY": "bluray"}
MODIFIERS = {"NONE": "none", "REGIONAL": "regional", "SCREENER": "screener",
             "RAWHD": "rawhd", "BRDISK": "brdisk", "REMUX": "remux"}
LANGUAGES = {  # Arr language name -> ISO 639-1; "Unknown" is the agreed sentinel
    "Unknown": "Unknown", "English": "en", "French": "fr", "Spanish": "es", "German": "de",
    "Italian": "it", "Danish": "da", "Dutch": "nl", "Japanese": "ja", "Icelandic": "is",
    "Chinese": "zh", "Russian": "ru", "Polish": "pl", "Vietnamese": "vi", "Swedish": "sv",
    "Norwegian": "no", "Finnish": "fi", "Turkish": "tr", "Portuguese": "pt", "Greek": "el",
    "Korean": "ko", "Hungarian": "hu", "Hebrew": "he", "Lithuanian": "lt", "Czech": "cs",
    "Hindi": "hi", "Romanian": "ro", "Thai": "th", "Bulgarian": "bg", "Arabic": "ar",
    "Ukrainian": "uk", "Persian": "fa", "Bengali": "bn", "Slovak": "sk", "Latvian": "lv",
    "Catalan": "ca", "Croatian": "hr", "Serbian": "sr", "Bosnian": "bs", "Estonian": "et",
    "Tamil": "ta", "Indonesian": "id", "Telugu": "te", "Macedonian": "mk", "Slovenian": "sl",
    "Malayalam": "ml", "Kannada": "kn", "Albanian": "sq", "Afrikaans": "af", "Marathi": "mr",
    "Tagalog": "tl", "Urdu": "ur", "Romansh": "rm", "Mongolian": "mn", "Georgian": "ka",
    "Azerbaijani": "az", "Uzbek": "uz",
}
# The one helper accepted, pinned by sha256 over its rendered declaration (see helper_fingerprint).
# Any other body, overload or revision is "helper-call-not-expanded". Audited semantics:
#   sonarr: asserts QualityModel.Quality equals the Quality argument, and
#           Revision.Version == (proper ? 2 : 1).
#   radarr: asserts Source always, Resolution only when not Unknown, Modifier only when not
#           NONE, and Revision.Version == (proper ? 2 : 1).
HELPER = "ParseAndVerifyQuality"
HELPER_FINGERPRINTS = {
    "sonarr": "ba5b2c581cf1a8899432744bbdd3cc202e8eadcd897e896dfbb3ed13aed4e630",
    "radarr": "7cba186a4b3bb3f401e2971a59efa55989d8a8abc066fa1b6d78cb3ceeb69a80",
}
# Sonarr's RSS reader rewrites every feed with XmlCleaner.ReplaceUnicode before parsing, and its
# Unicode parser tests apply the same rewrite to their input. The statement
# `x = XmlCleaner.ReplaceUnicode(x)` is modelled (xml_cleaner_replace_unicode) only when the pinned
# XmlCleaner.cs has exactly the audited raw bytes (sha256 below); otherwise it stays unsupported.
XML_CLEANER = "src/NzbDrone.Core/Indexers/XmlCleaner.cs"
XML_CLEANER_SHA256 = "17d0e98c3d58ca74471a908585e103cc0a2c47d792c37dad42b7f35f2e8bf283"
SKIP_ROW_ARGS = {"Ignore", "IgnoreReason", "Explicit", "ExpectedResult"}
# Apps whose revision assertions are projected as partial revision objects. Each asserted
# field (real, version, is_repack) is compared alone; unasserted fields are never filled
# in. Both pinned apps are projected; the set stays so a new app opts in explicitly.
REVISION_APPS = {"radarr", "sonarr"}
# Apps whose contains-only language assertions are projected. A language axis asserted only
# through Contain(...) becomes the `language_contains` axis: the listed languages must all be
# among the parsed languages, and any other parsed language is allowed. Any count, exact,
# First/Single or other list constraint keeps the exact `language` rules instead.
CONTAINS_APPS = {"radarr", "sonarr"}
# Apps whose whole-result null checks on a context parse (ParseTitle, ParseMovieTitle) are
# projected as the boolean structure axis `rejected`: Should().BeNull() asserts true and a
# direct Should().NotBeNull() asserts false. A `result.Should().NotBeNull()` on a bound
# local stays neutral, so earlier cases keep their axes. Folder-mode parses are projected
# the same way.
REJECTION_APPS = {"radarr", "sonarr"}
# Path entries resolve a file path with folder fallbacks. Their cases carry the hint
# `entry: path`. The path must be OS-agnostic (`"...".AsOsAgnostic()` in a generator row or
# `path.AsOsAgnostic()` at the call), which is the identity on Windows: the literal is kept as
# written and both '/' and '\\' separate its components, as .NET reads it there.
PATH_ENTRIES = {"Parser.Parser.ParsePath": "episode", "Parser.Parser.ParseMoviePath": "movie"}
# Folder-mode entries parse a title with the folder flag set, which accepts year-first names.
# Their cases carry the hint `entry: folder`. Only a literal `true` flag on a bound string is
# recognised; any other flag argument stays an unsupported subject.
FOLDER_ENTRIES = {"Parser.Parser.ParseMovieTitle": "movie"}


# Whole-quality assertions: an app's Quality.cs member expands into source, resolution and
# modifier. Sonarr's comes from the helper or a generator row; Radarr's from a path entry.
WHOLE_QUALITY = {"@sonarr-quality", "@radarr-quality"}


class PathInput(str):
    """An input string that a path entry parses as a file path."""


class FolderInput(str):
    """An input string that a folder-mode entry parses as a folder name."""


def entry_mode(text):
    """The corpus entry hint for an input string: "path", "folder" or "" for a title."""
    return "path" if isinstance(text, PathInput) else "folder" if isinstance(text, FolderInput) else ""


class Unsupported(Exception):
    pass


# ------------------------------------------------------------------ lexing

TOKEN = re.compile(r"""
    (?P<ws>\s+) | (?P<comment>//[^\n]*|/\*.*?\*/)
  | (?P<verbatim>@"(?:[^"]|"")*") | (?P<string>"(?:[^"\\\n]|\\.)*") | (?P<char>'(?:[^'\\\n]|\\.)+')
  | (?P<num>\d+(?:\.\d+)?[mMdDfFL]?) | (?P<ident>@?[A-Za-z_]\w*)
  | (?P<punct>=>|==|!=|&&|\|\||[^\s\w])
""", re.X | re.S)


def lex(text):
    """Tokens as (kind, value, line). Comments are dropped. Unknown escapes fail closed."""
    try:
        return _lex(text)
    except ValueError as e:
        raise Unsupported("unparsed-literal") from e


def _lex(text):
    tokens, line = [], 1
    for m in TOKEN.finditer(text):
        kind, raw = m.lastgroup, m[0]
        if kind == "verbatim":
            tokens.append(("str", raw[2:-1].replace('""', '"'), line))
        elif kind == "string":
            if raw.startswith('"') and tokens and tokens[-1][1] == "$":
                raise Unsupported("interpolated-string")
            tokens.append(("str", json.loads(re.sub(r"\\(?=')", "", raw)), line))
        elif kind == "char":
            tokens.append(("char", json.loads('"' + raw[1:-1].replace('"', '\\"') + '"'), line))
        elif kind == "num":
            text_num = raw.rstrip("mMdDfFL")
            tokens.append(("num", float(text_num) if "." in text_num else int(text_num), line))
        elif kind in ("ident", "punct"):
            tokens.append((kind, raw.lstrip("@") if kind == "ident" else raw, line))
        line += raw.count("\n")
    return tokens


def close_of(tokens, start):
    pairs, depth = {"(": ")", "[": "]", "{": "}"}, []
    for k in range(start, len(tokens)):
        v = tokens[k][1] if tokens[k][0] == "punct" else None
        if v in pairs:
            depth.append(pairs[v])
        elif v in (")", "]", "}"):
            if not depth or depth.pop() != v:
                raise Unsupported("unbalanced")
            if not depth:
                return k
    raise Unsupported("unbalanced")


def split(tokens, sep=","):
    parts, cur, depth = [], [], 0
    for t in tokens:
        if t[0] == "punct" and t[1] in "([{":
            depth += 1
        elif t[0] == "punct" and t[1] in ")]}":
            depth -= 1
        if depth == 0 and t[0] == "punct" and t[1] == sep:
            parts.append(cur)
            cur = []
        else:
            cur.append(t)
    return parts + [cur] if cur or parts else []


def render(tokens):
    """Normalise tokens to compact text. Literals become #n placeholders."""
    out, literals = [], []
    for kind, value, _ in tokens:
        if kind in ("str", "char", "num"):
            literals.append(value)
            piece = f"#{len(literals) - 1}"
        else:
            piece = value
        if out and kind == "ident" and re.match(r"[\w#]", out[-1][-1]):
            out.append(" ")
        out.append(piece)
    return "".join(out), literals


# ------------------------------------------------------------- values

def literal(tokens, generated=False):
    """A TestCase argument: literal, null/bool, Enum.Member, or a literal array.

    In generator rows a `"...".AsOsAgnostic()` path is kept as an opaque marker, so the row
    is discovered and then skipped at its path entry rather than as an unparsed argument.
    """
    text, lits = render(tokens)
    if generated and (m := re.fullmatch(r"#(\d+)\.AsOsAgnostic\(\)", text)) and isinstance(lits[int(m[1])], str):
        return ("os-agnostic-path", lits[int(m[1])])
    if m := re.fullmatch(r"(-?)#(\d+)", text):
        v = lits[int(m[2])]
        if m[1] and not isinstance(v, (int, float)):
            raise Unsupported("unparsed-argument")
        return -v if m[1] else v
    if text in ("null", "true", "false"):
        return {"null": None, "true": True, "false": False}[text]
    if m := re.fullmatch(r"(Quality|QualitySource|Resolution|Modifier|Language)\.(\w+)", text):
        return (m[1], m[2])
    if m := re.fullmatch(r"new(?: ?(?:int|string))?\[\]\{(.*)\}", text):
        items = [i for i in m[1].split(",") if i]
        if all(re.fullmatch(r"-?#\d+", i) for i in items):
            return [(-1 if i[0] == "-" else 1) * lits[int(i.lstrip("-#"))] for i in items]
    raise Unsupported("unparsed-argument")


# ------------------------------------------------------- methods and rows

def methods_of(tokens):
    """Yield (name, params, body_tokens, attribute_groups) for public void methods."""
    for k in range(len(tokens) - 3):
        if tokens[k][1] == "public" and tokens[k + 1][1] == "void" and tokens[k + 2][0] == "ident" \
                and tokens[k + 3][1] == "(":
            close = close_of(tokens, k + 3)
            if close + 1 >= len(tokens) or tokens[close + 1][1] != "{":
                continue
            end = close_of(tokens, close + 1)
            params = []
            for part in split(tokens[k + 4:close]):
                head = split(part, "=")
                name = [t[1] for t in head[0] if t[0] == "ident"][-1]
                params.append((name, literal(head[1]) if len(head) > 1 else Unsupported, part[0][1] == "params"))
            groups, j = [], k - 1
            while j >= 0 and tokens[j][1] == "]":
                depth, start = 0, j
                while start >= 0:
                    if tokens[start][1] in (")", "]", "}") and tokens[start][0] == "punct":
                        depth += 1
                    elif tokens[start][1] in ("(", "[", "{") and tokens[start][0] == "punct":
                        depth -= 1
                        if depth == 0:
                            break
                    start -= 1
                groups.insert(0, tokens[start + 1:j])
                j = start - 1
            attrs = [a for g in groups for a in split(g) if a]
            yield tokens[k + 2][1], params, tokens[close + 2:end], attrs


def bind(params, args):
    env = {}
    for k, (name, default, is_params) in enumerate(params):
        if is_params:
            env[name] = list(args[k:])
            return env
        if k < len(args):
            env[name] = args[k]
        elif default is not Unsupported:
            env[name] = default
        else:
            raise Unsupported("arity-mismatch")
    if len(args) > len(params):
        raise Unsupported("arity-mismatch")
    return env


def generator_fields(tokens):
    """Map NAME to its rows for each `public static object[] NAME = { new object[] { ... }, ... };`.

    A row is (line, args), or (line, Unsupported) when it is not a literal `new object[]` row.
    """
    fields = {}
    for k in range(len(tokens) - 7):
        if [t[1] for t in tokens[k:k + 5]] == ["public", "static", "object", "[", "]"] \
                and tokens[k + 5][0] == "ident" and tokens[k + 6][1] == "=" and tokens[k + 7][1] == "{":
            rows = []
            for element in split(tokens[k + 8:close_of(tokens, k + 7)]):
                if not element:  # a stray separator, not a row
                    continue
                try:
                    if [t[1] for t in element[:5]] != ["new", "object", "[", "]", "{"] \
                            or close_of(element, 4) != len(element) - 1:
                        raise Unsupported("unparsed-generator-row")
                    rows.append((element[0][2], [literal(p, generated=True) for p in split(element[5:-1])]))
                except Unsupported as e:
                    rows.append((element[0][2], e))
            fields[tokens[k + 5][1]] = rows
    return fields


def generator_source(attr):
    """The field named by [TestCaseSource(nameof(X))] or [TestCaseSource("X")], else None."""
    text, lits = render(attr)
    if m := re.fullmatch(r"TestCaseSource\(nameof\((\w+)\)\)", text):
        return m[1]
    if (m := re.fullmatch(r"TestCaseSource\(#(\d+)\)", text)) and isinstance(lits[int(m[1])], str):
        return lits[int(m[1])]
    return None


def helper_fingerprint(tokens):
    """sha256 of the single private ParseAndVerifyQuality declaration, or None if absent/ambiguous."""
    found = []
    for k in range(len(tokens) - 3):
        if tokens[k][1] == "private" and tokens[k + 1][1] == "void" and tokens[k + 2][1] == HELPER:
            end = close_of(tokens, close_of(tokens, k + 3) + 1)
            found.append(hashlib.sha256(json.dumps(render(tokens[k:end + 1])).encode()).hexdigest())
    return found[0] if len(found) == 1 else None


def helper_facts(app, title, args):
    """Facts for the fingerprinted helper call; args are evaluated values after the title."""
    def version(proper):  # both pinned bodies assert Version == (proper ? 2 : 1)
        return (2 if proper else 1) if isinstance(proper, bool) else None

    if app == "sonarr" and len(args) == 2 and isinstance(args[0], tuple) and args[0][0] == "Quality":
        return [(title, "quality", "@sonarr-quality", None, "Be", args[0]),
                (title, "quality", "Revision.Version", None, "Be", version(args[1]))]
    if app == "radarr" and len(args) in (3, 4):
        source, resolution = args[0], args[2]
        modifier = args[3] if len(args) == 4 else ("Modifier", "NONE")
        facts = [(title, "quality", "Quality.Source", None, "Be", source),
                 (title, "quality", "Revision.Version", None, "Be", version(args[1]))]
        if resolution != ("Resolution", "Unknown"):
            facts.append((title, "quality", "Quality.Resolution", None, "Be", resolution))
        if modifier != ("Modifier", "NONE"):
            facts.append((title, "quality", "Quality.Modifier", None, "Be", modifier))
        return facts
    raise Unsupported("helper-call-not-expanded")


# ---------------------------------------------------------- statements

ASSERT = re.compile(r"(?P<subject>.+?)\.Should\(\)\.(?P<verb>@?\w+)\((?P<arg>[^;]*)\)")
ACCESSOR = re.compile(r"(?P<path>.*?)(?:\.(?P<acc>First|Single|SingleOrDefault)\(\)|\.(?P<count>Count))?")
NEUTRAL = re.compile(r"(result|\w+)\.Should\(\)\.NotBeNull\(\)|ExceptionVerification\.\w+\(\)")
# A brace-free array literal, `new[] { a, b }` or `new int[] { ... }`. It is rewritten to the
# marker `@array(a,b)`, which is accepted only as the argument of an exact list assertion
# (BeEquivalentTo or Equal); anywhere else the statement fails closed.
ARRAY = re.compile(r"new(?: ?(?:int|string|Language))?\[\]\{([^{};]*)\}")
EXACT_LIST_VERBS = ("BeEquivalentTo", "Equal")
# Keep both the arithmetic and the materialized list bounded.
INT32_MIN, INT32_MAX, MAX_RANGE = -2**31, 2**31 - 1, 1000
TITLE_GAP = re.compile(r" +(?:(?P<open>\( *)?aka|/) +", re.I | re.ASCII)
# Radarr's ordered title-list check: the count equals the expected array's length, then a
# `for` loop from 0 in steps of 1 compares every MovieTitles[i] with expected[i]. Together they
# assert the whole list in order. It is rewritten to the synthetic verb `@InOrder`.
TITLES_LOOP = re.compile(
    r"(\w+)\.MovieTitles\.Count\.Should\(\)\.Be\((\w+)\.Length\);"
    r"for\(var (\w+)=#(\d+);\3<\1\.MovieTitles\.Count;\3\+=#(\d+)\)"
    r"\{\1\.MovieTitles\[\3\]\.Should\(\)\.Be\(\2\[\3\]\);\}")


def statements(body):
    """Body statements as rendered text, with an AssertionScope using-block unwrapped."""
    text, lits = render(body)
    scope = "using(new AssertionScope()){"
    if text.count(scope) == 1 and text.endswith("}"):  # one trailing AssertionScope block only
        text = text.replace(scope, ";")[:-1]

    def titles_loop(m):
        if type(lits[int(m[4])]) is not int or lits[int(m[4])] != 0 \
                or type(lits[int(m[5])]) is not int or lits[int(m[5])] != 1:
            return m[0]  # any other loop stays a block statement
        return f"{m[1]}.MovieTitles.Should().@InOrder({m[2]});"

    text = ARRAY.sub(lambda m: f"@array({m[1]})", TITLES_LOOP.sub(titles_loop, text))
    if "{" in text or "}" in text:
        raise Unsupported("block-statement")
    return [s for s in text.split(";") if s], lits


def run_method(app, body, env, helper_ok=False, rewrite_ok=False):
    """Return a list of (input, kind, property, accessor, verb, value) facts, or raise."""
    stmts, lits = statements(body)
    return run_statements(app, stmts, lits, env, helper_ok, rewrite_ok=rewrite_ok)


LOOP = re.compile(r"foreach\(var (\w+) in new char\[\]\{(#\d+(?:,#\d+)*)\}\)\{([^{}]*)\}")


def run_generated(app, body, env, helper_ok, ref, rewrite_ok=False):
    """Facts per expanded title of one generator row: [(iteration or None, facts)], or raise.

    The body is either a plain statement list or exactly one `foreach` over a literal char
    array wrapping a plain statement list. Each iteration yields its own title.
    """
    text, lits = render(body)
    if loop := LOOP.fullmatch(text):
        chars = [lits[int(i[1:])] for i in loop[2].split(",")]
        if not all(isinstance(c, str) and len(c) == 1 for c in chars):
            raise Unsupported("unsupported-loop")
        stmts = [s for s in loop[3].split(";") if s]
        return [(n + 1, run_statements(app, stmts, lits, {**env, loop[1]: c}, helper_ok, ref, rewrite_ok))
                for n, c in enumerate(chars)]
    if text.startswith("foreach("):
        raise Unsupported("unsupported-loop")
    stmts, lits = statements(body)
    return [(None, run_statements(app, stmts, lits, dict(env), helper_ok, ref, rewrite_ok))]


def xml_cleaner_replace_unicode(text):
    """Model of Sonarr's pinned XmlCleaner.ReplaceUnicode (Indexers/XmlCleaner.cs).

    It drops every UTF-16 code unit outside the XML 1.0 character ranges: tab, LF, CR,
    U+0020..U+D7FF and U+E000..U+FFFD. Surrogate halves are outside those ranges, so a
    character beyond the Basic Multilingual Plane is dropped whole.
    """
    keep = lambda o: o in (0x09, 0x0A, 0x0D) or 0x20 <= o <= 0xD7FF or 0xE000 <= o <= 0xFFFD
    return "".join(c for c in text if keep(ord(c)))


def run_statements(app, stmts, lits, env, helper_ok=False, ref=None, rewrite_ok=False):
    """Facts for one statement list. A ref marks a generator row and enables its shapes."""
    entries = {**APPS[app]["entries"], **SHARED_ENTRIES}
    generated = ref is not None
    bound, facts, prefixes = {}, [], {}

    def formatted(fmt, arg):  # generator rows only: string.Format(literal, one argument)
        if not isinstance(fmt, str) or fmt.count("{0}") != 1 or fmt.replace("{0}", "").count("{") \
                or fmt.replace("{0}", "").count("}"):
            raise Unsupported("unsupported-local")
        if (m := re.fullmatch(r"(\w+)\.Name", arg)) and isinstance(env.get(m[1]), tuple) \
                and env[m[1]][0] == "Quality" and env[m[1]][1] in ref.get("quality_names", {}):
            return fmt.replace("{0}", ref["quality_names"][env[m[1]][1]])
        if (m := re.fullmatch(r"(\w+)\.Replace\(#(\d+),(\w+)\)", arg)) and isinstance(env.get(m[1]), str) \
                and isinstance(lits[int(m[2])], str) and len(lits[int(m[2])]) == 1 \
                and isinstance(env.get(m[3]), str) and len(env[m[3]]) == 1:
            return fmt.replace("{0}", env[m[1]].replace(lits[int(m[2])], env[m[3]]))
        raise Unsupported("unsupported-local")

    def value(arg):
        if arg in env:
            return env[arg]
        if m := re.fullmatch(r"#(\d+)", arg):
            return lits[int(m[1])]
        if arg in ("null", "true", "false"):
            return {"null": None, "true": True, "false": False}[arg]
        if m := re.fullmatch(r"(Language|Modifier|QualitySource|Quality|Resolution)\.(\w+)", arg):
            return (m[1], m[2])
        if m := re.fullmatch(r"\(int\)Resolution\.(\w+)", arg):
            return ("Resolution", m[1])
        if m := re.fullmatch(r"\(Language\)(\w+)", arg):
            if isinstance(env.get(m[1]), str):
                return ("Language", env[m[1]])
        if m := re.fullmatch(r"@array\((.*)\)", arg):
            return [value(i) for i in m[1].split(",") if i]
        if m := re.fullmatch(r"(\w+)\.ToString\(Episode\.AIR_DATE_FORMAT\)", arg):
            if isinstance(bound.get(m[1]), tuple) and bound[m[1]][0] == "date":
                return bound[m[1]][1]
        raise Unsupported("unsupported-argument")

    def entry(text):
        if (f := re.fullmatch(r"([\w.]+)\((\w+),true\)(.*)", text)) and f[1] in FOLDER_ENTRIES:
            if FOLDER_ENTRIES[f[1]] not in entries.values() or not isinstance(env.get(f[2]), str):
                raise Unsupported("unsupported-subject")
            return (FOLDER_ENTRIES[f[1]], FolderInput(env[f[2]])), f[3]
        if (p := re.fullmatch(r"([\w.]+)\((\w+)(\.AsOsAgnostic\(\))?\)(.*)", text)) and p[1] in PATH_ENTRIES:
            arg = env.get(p[2])
            if PATH_ENTRIES[p[1]] not in entries.values():
                raise Unsupported("unsupported-subject")
            if isinstance(arg, tuple) and arg[0] == "os-agnostic-path" and not p[3]:
                return (PATH_ENTRIES[p[1]], PathInput(arg[1])), p[4]
            if isinstance(arg, str) and p[3]:
                return (PATH_ENTRIES[p[1]], PathInput(arg)), p[4]
            raise Unsupported("path-not-os-agnostic")
        m = re.fullmatch(r"([\w.]+)\((\w+)\)(.*)", text)
        if not m or m[1] not in entries or not isinstance(env.get(m[2]), str):
            raise Unsupported("unsupported-subject")
        return (entries[m[1]], env[m[2]]), m[3]

    for s in stmts:
        if NEUTRAL.fullmatch(s):
            continue
        if (m := re.fullmatch(r"(\w+)=XmlCleaner\.ReplaceUnicode\(\1\)", s)) and isinstance(env.get(m[1]), str) \
                and rewrite_ok and not bound and not facts:
            env[m[1]] = xml_cleaner_replace_unicode(env[m[1]])  # the rewrite Sonarr's RSS reader applies
            continue
        if m := re.fullmatch(r"var (\w+)=(.+)", s):
            if generated and (f := re.fullmatch(r"string\.Format\(#(\d+),(.+)\)", m[2])):
                env[m[1]] = formatted(lits[int(f[1])], f[2])
                continue
            if r := re.fullmatch(r"Enumerable\.Range\((\w+|#\d+),(?:(\w+|#\d+)|(\w+)-(\w+)\+#(\d+))\)"
                                 r"\.ToArray\(\)", m[2]):
                # Range(start, count): count is one value or `last - first + n` over int values.
                parts = [value(r[1])] + ([value(r[2])] if r[2] else [value(r[3]), value(r[4]), lits[int(r[5])]])
                if not all(type(v) is int for v in parts):
                    raise Unsupported("unsupported-local")
                if not all(INT32_MIN <= v <= INT32_MAX for v in parts):
                    raise Unsupported("range-out-of-bounds")
                start, count = parts[:2]
                if not r[2]:
                    # Reject overflow at either step of the C# int expression.
                    difference = count - parts[2]
                    count = difference + parts[3]
                    if not (INT32_MIN <= difference <= INT32_MAX and INT32_MIN <= count <= INT32_MAX):
                        raise Unsupported("range-out-of-bounds")
                if count < 0:  # .NET throws ArgumentOutOfRangeException
                    raise Unsupported("unsupported-local")
                stop = start + count
                if count > MAX_RANGE or stop - 1 > INT32_MAX:
                    raise Unsupported("range-out-of-bounds")
                env[m[1]] = list(range(start, stop))
                continue
            if d := re.fullmatch(r"new DateTime\((\w+),(\w+),(\w+)\)", m[2]):
                y, mo, da = (env.get(g) for g in d.groups())
                if not all(isinstance(v, int) for v in (y, mo, da)):
                    raise Unsupported("unsupported-local")
                bound[m[1]] = ("date", f"{y:04d}-{mo:02d}-{da:02d}")
            else:
                bound_entry, tail = entry(m[2])
                # A local may name a plain property path of a context parse (no call, index or
                # accessor); its assertions read that path. Anything else is not modelled.
                if tail and not (bound_entry[0] in CONTEXT_ENTRIES and re.fullmatch(r"(\.[A-Za-z]\w*)+", tail)):
                    raise Unsupported("unsupported-local")
                bound[m[1]] = bound_entry
                prefixes[m[1]] = tail
            continue
        if (m := re.fullmatch(HELPER + r"\((\w+),(.+)\)", s)) and helper_ok and isinstance(env.get(m[1]), str):
            facts.extend(helper_facts(app, env[m[1]], [value(a) for a in m[2].split(",")]))
            continue
        m = ASSERT.fullmatch(s)
        if not m:
            if re.fullmatch(r"\w+\(.*\)", s):
                raise Unsupported("helper-call-not-expanded")
            raise Unsupported("unsupported-statement")
        subject = m["subject"]
        head, _, rest = subject.partition(".")
        if head in bound and isinstance(bound[head][0], str):
            (kind, text), tail = bound[head], prefixes.get(head, "") + ("." + rest if rest else "")
        else:
            (kind, text), tail = entry(subject)
        a = ACCESSOR.fullmatch(tail)
        prop = a["path"].lstrip(".")
        acc = a["acc"] or a["count"]
        if (i := re.fullmatch(r"(\w+)\[#(\d+)\]", prop)) and not acc and type(lits[int(i[2])]) is int:
            if lits[int(i[2])] != 0:
                raise Unsupported("unsupported-accessor")
            prop, acc = i[1], "First"  # list[0] is First()
        if "(" in prop or "[" in prop:
            raise Unsupported("unsupported-accessor")
        if generated and app == "sonarr" and kind == "quality" and prop == "Quality" and not acc:
            prop = "@sonarr-quality"  # QualityModel.Quality equals a Quality.cs member, as in the helper
        if generated and kind in CONTEXT_ENTRIES and prop == "Quality.Quality" and not acc:
            prop = f"@{app}-quality"  # the parse result's QualityModel.Quality, likewise
        arg = m["arg"]
        if arg.startswith("@array(") and (m["verb"] not in EXACT_LIST_VERBS or acc) and not unaxed(kind, prop):
            raise Unsupported("unsupported-argument")
        if m["verb"] == "@InOrder" and not (kind == "movie" and prop == "MovieTitles" and not acc):
            raise Unsupported("unsupported-statement")
        try:
            val = value(arg) if arg else None
        except Unsupported:
            # An argument the exporter cannot read (a cast, an unknown enum) is harmless on a
            # property with no corpus axis: projection counts it as no-corpus-axis unread.
            if not unaxed(kind, prop):
                raise
            val = UNREAD
        facts.append((text, kind, prop, acc, m["verb"], val))
    return facts


UNREAD = object()  # the value of an assertion on a property that has no corpus axis


def unaxed(kind, prop):
    """Whether no corpus axis reads this (entry kind, property path)."""
    return bool(prop) and not prop.startswith("@") and (kind, prop) not in PROPERTIES \
        and not (kind == "movie" and prop == "MovieTitles")


# ------------------------------------------------------------ projection

def project(app, kind, facts, ref):
    """Fold one input's facts into (structure, attributes, unprojected, normalized) counters.

    Every recognised assertion that does not become a corpus value is counted in
    `unprojected`, by reason. A failure on an axis poisons that whole axis.
    Absence spellings that were converted to null or [] are counted in `normalized`.
    """
    unprojected, normalized, groups, poisoned = Counter(), Counter(), {}, set()
    for _, entry_kind, prop, acc, verb, val in facts:
        if (prop == "" and entry_kind in CONTEXT_ENTRIES and app in REJECTION_APPS and not acc
                and verb in ("BeNull", "NotBeNull") and val is None):
            # The whole parse result is null (rejected) or not null (accepted).
            groups.setdefault(("structure", "rejected"), []).append(("bool", "Be", verb == "BeNull"))
            continue
        if verb in ("NotBeNull", "NotBeEmpty") and not acc:
            unprojected["implied-not-null-check"] += 1
            continue
        if prop == "" and entry_kind in CONTEXT_ENTRIES:
            unprojected["rejection-or-whole-result"] += 1
            continue
        if entry_kind == "movie" and prop == "MovieTitles":
            # Radarr's MovieTitles is the whole cleaned name followed by its AKA- or
            # slash-separated parts; a name without a separator stands alone. In the corpus
            # vocabulary the first part is the title and the other parts, in order, are the
            # alternate titles (the synthetic corpus asserts AKA names the same way).
            if verb != "@InOrder" or acc or not isinstance(val, list) or not val \
                    or not all(isinstance(t, str) and t.strip() for t in val):
                unprojected["no-corpus-axis:movie.MovieTitles"] += 1
                continue
            parts = val[1:] or val
            if val[0] in val[1:] or len(set(parts)) != len(parts):  # not a shape Radarr builds
                unprojected["ambiguous-movie-titles"] += 1
                continue
            if len(val) > 1 and not decomposes(val[0], parts):
                unprojected["undecomposed-movie-titles"] += 1
                continue
            groups.setdefault(("structure", "title"), []).append(("string", "Be", parts[0]))
            groups.setdefault(("structure", "alternate_titles"), []).append(("ordered", "Be", parts[1:]))
            continue
        target = (("attributes", "quality", prop[1:]) if prop in WHOLE_QUALITY
                  else PROPERTIES.get((entry_kind, prop)))
        if target is None:
            unprojected[f"no-corpus-axis:{entry_kind}.{prop}"] += 1
            continue
        if target[2] == "revision:is_repack" and verb in ("BeTrue", "BeFalse") and not acc:
            val, verb = verb == "BeTrue", "Be"
        try:
            shape, v, note = convert(app, target[2], val, ref)
            if note:
                normalized[note] += 1
            if shape in ("sonarr-quality", "radarr-quality"):  # three scalar axes; Unknown asserts no modifier
                for axis, part in zip(("source", "resolution", "modifier"), v):
                    if axis != "modifier" or v[0] is not None:
                        groups.setdefault(("attributes", axis), []).append(("scalar", verb, part))
                continue
            groups.setdefault(target[:2], []).append((shape, f"{acc}.{verb}" if acc else verb, v))
        except Unsupported as e:
            unprojected[str(e)] += 1
            if target[2] in ("sonarr-quality", "radarr-quality"):  # poison every axis it expands into
                poisoned.update(("attributes", axis) for axis in ("source", "resolution", "modifier"))
            else:
                poisoned.add(target[:2])
    if any(v for *_, v in groups.get(("structure", "rejected"), [])) and \
            any(f[2] != "" or f[1] not in CONTEXT_ENTRIES or f[4] != "BeNull" for f in facts):
        # A null result has no properties: a rejection beside any other assertion on the
        # input is contradictory, so nothing is projected for it rather than half of it.
        return {}, {}, Counter({"conflicting-assertions:rejected": len(facts)}), Counter()
    out = {"structure": {}, "attributes": {}}
    for key in sorted(poisoned):
        unprojected[f"axis-poisoned:{key[1]}"] += len(groups.pop(key, []))
    for (section, axis), items in sorted(groups.items()):
        if (axis == "language" and app in CONTAINS_APPS and items
                and all(shape == "languages" and op == "Contain" for shape, op, _ in items)):
            axis, items = "language_contains", [("members", "Be", list(dict.fromkeys(v for *_, v in items)))]
        try:
            out[section][axis] = validate(kind, axis, items[0][2] if axis == "language_contains"
                                          else fold(axis, items))
        except Unsupported as e:
            unprojected[f"{e}:{axis}"] += len(items)
    return out["structure"], out["attributes"], unprojected, normalized


def decomposes(name, parts):
    """Match the asserted parts in order, consuming the whole name."""
    at, closing = 0, ""
    for index, part in enumerate(parts):
        if index:
            gap = TITLE_GAP.match(name, at)
            if not gap:
                return False
            if gap["open"]:
                if index != len(parts) - 1:
                    return False
                closing = ")"
            at = gap.end()
        if not name.startswith(part, at):
            return False
        at += len(part)
    return name[at:] == closing


def convert(app, shape, val, ref):
    """Convert one expected value to the corpus vocabulary: (shape, value, normalization note)."""
    if shape.startswith("revision:"):  # one asserted field of a partial revision object
        field = shape.partition(":")[2]
        if app not in REVISION_APPS:
            raise Unsupported("partial-revision")
        ok = isinstance(val, bool) if field == "is_repack" else \
            type(val) is int and val >= (1 if field == "version" else 0)
        if not ok:
            raise Unsupported(f"type-mismatch:revision.{field}")
        return "revision", {field: val}, None
    if shape == "radarr-quality":  # Radarr Quality.cs declaration -> (source, resolution, modifier)
        if not (isinstance(val, tuple) and val[0] == "Quality" and val[1] in ref.get("qualities", {})):
            raise Unsupported("unknown-enum:quality")
        source, resolution, modifier = ref["qualities"][val[1]]
        return shape, (RADARR_SOURCES[source], resolution or None, MODIFIERS[modifier]), \
            None if RADARR_SOURCES[source] else "radarr-quality-unknown-to-null"
    if shape == "sonarr-quality":  # Quality.cs declaration -> (source, resolution, modifier)
        if not (isinstance(val, tuple) and val[0] == "Quality" and val[1] in ref["qualities"]):
            raise Unsupported("unknown-enum:quality")
        source, modifier = SONARR_SOURCES[ref["qualities"][val[1]][0]]
        return shape, (source, ref["qualities"][val[1]][1] or None, modifier), \
            None if source else "sonarr-quality-unknown-to-null"
    if shape == "resolution":
        if isinstance(val, tuple):
            if val[0] != "Resolution" or val[1] not in ref.get("resolutions", {}):
                raise Unsupported("unknown-enum:resolution")
            val = ref["resolutions"][val[1]]
        if type(val) is not int:
            raise Unsupported("type-mismatch:resolution")
        return "scalar", val or None, None if val else "resolution-unknown-or-0-to-null"
    if shape in ("source", "modifier"):  # explicit enum conversion
        table = {"source": RADARR_SOURCES if app == "radarr" else {k: v[0] for k, v in SONARR_SOURCES.items()},
                 "modifier": MODIFIERS}[shape]
        enum = "QualitySource" if shape == "source" else "Modifier"
        if not (isinstance(val, tuple) and val[0] == enum and val[1] in table):
            raise Unsupported(f"unknown-enum:{shape}")
        out = table[val[1]]
        return "scalar", out, None if out else "source-unknown-to-null"
    if shape == "languages" and isinstance(val, list) and val and all(isinstance(v, tuple) for v in val):
        return shape, [convert(app, shape, v, ref)[1] for v in val], None  # an exact array literal
    if shape == "languages" and isinstance(val, tuple):
        name = next((n for n in LANGUAGES if val[0] == "Language" and n.lower() == val[1].lower()), None)
        if name is None:
            raise Unsupported(f"language-without-iso639-1:{val[1]}")
        return shape, LANGUAGES[name], None
    if isinstance(val, tuple):
        raise Unsupported(f"type-mismatch:{shape}")
    if shape in ("year", "id") and val == 0:
        return shape, None, f"{shape}-0-to-null"  # Radarr uses 0 for no year / no id
    if shape == "string" and val == "":
        return shape, None, "empty-string-to-null"
    if shape == "subs":  # Radarr returns a raw token (for example a *SUB tag), not a language code
        if val not in ("", None):
            raise Unsupported("hardcoded-subs-raw-token")
        return "wrap", None, "absent-hardcoded-subs-to-null"
    if shape == "wrap" and val in ("", None):
        return shape, val, "absent-edition-to-empty-list"
    return shape, val, None


def fold(axis, items):
    shape = items[0][0]
    if shape in ("scalar", "string", "int", "year", "id", "bool", "ordered"):
        values = set()
        for _, op, v in items:
            if op in ("BeTrue", "BeFalse"):
                v = op == "BeTrue"
            elif op == "BeNull":
                v = None
            elif op != "Be":
                raise Unsupported(f"unsupported-verb:{op}")
            if shape == "bool" and not isinstance(v, bool):
                raise Unsupported("type-mismatch")
            values.add(json.dumps(v))
        if len(values) != 1:
            raise Unsupported("conflicting-assertions")
        return json.loads(values.pop())
    if len({item[0] for item in items}) != 1:
        raise Unsupported("mixed-shapes")
    if shape == "revision":  # merge asserted fields; a field asserted twice must agree
        merged = {}
        for _, op, v in items:
            if op != "Be":
                raise Unsupported(f"unsupported-verb:{op}")
            for field, value in v.items():
                if merged.setdefault(field, value) != value or type(merged[field]) is not type(value):
                    raise Unsupported("conflicting-assertions")
        return merged
    seen, wrapped = {}, []
    for _, op, v in items:
        if shape == "wrap":
            if op not in ("Be", "BeNull"):
                raise Unsupported(f"unsupported-verb:{op}")
            absent = op == "BeNull" or v in (None, "")
            value = (None if axis == "hardcoded_subs" else []) if absent else [v]
            if wrapped and wrapped[0] != value:
                raise Unsupported("conflicting-assertions")  # whole axis is dropped, never resurrected
            wrapped = [value]
            continue
        key = {"Be": "exact", "BeEmpty": "exact", "BeEquivalentTo": "exact", "Equal": "exact", "First.Be": "first",
               "Single.Be": "single", "SingleOrDefault.Be": "sod", "HaveCount": "count", "Count.Be": "count",
               "Contain": "members"}.get(op)
        if key is None:
            raise Unsupported(f"unsupported-verb:{op}")
        if op == "BeEmpty":
            v = []
        elif key == "exact" and not isinstance(v, list):
            v = [v]
        seen.setdefault(key, []).append(v)
    if shape == "wrap":
        return wrapped[0]
    return list_candidate(seen)


def list_candidate(seen):
    """Derive one exact set from list constraints, then check every constraint against it.

    Anything contradictory or not decidable raises, which poisons the axis.
    """
    def one(key):  # repeated scalar constraints must agree
        values = {json.dumps(v) for v in seen.get(key, [])}
        if len(values) > 1:
            raise Unsupported("conflicting-assertions")
        return json.loads(values.pop()) if values else None

    exacts = {json.dumps(sorted(v)) for v in seen.get("exact", [])}
    if len(exacts) > 1:
        raise Unsupported("conflicting-assertions")
    first, single, sod, count = one("first"), one("single"), one("sod"), one("count")
    members = list(dict.fromkeys(seen.get("members", [])))
    if exacts:
        candidate = json.loads(exacts.pop())
    elif single is not None:
        candidate = [single]
    elif first is not None and count == 1:
        candidate = [first]
    elif members and count == len(members):
        candidate = members
    elif members:  # Contain alone becomes language_contains in project(); First() leaves order unknown
        raise Unsupported("contains-only" if first is None and sod is None else "partial-list-assertion")
    elif sod not in (None, 0):
        candidate = [sod]
    elif sod == 0:
        raise Unsupported("ambiguous-single-or-default-zero")
    else:
        raise Unsupported("partial-list-assertion")
    checks = [count is None or count == len(candidate),
              single is None or candidate == [single],
              first is None or (len(candidate) == 1 and candidate[0] == first),  # order unknown otherwise
              sod is None or (candidate == [] and sod == 0) or candidate == [sod],
              all(m in candidate for m in members)]
    if not all(checks):
        raise Unsupported("conflicting-assertions")
    return candidate


TV_ONLY = {"seasons", "episodes", "absolute_numbers", "air_date", "air_date_part", "full_season",
           "multi_season", "partial_season", "possible_special", "special"}
MOVIE_ONLY = {"editions", "imdb_id", "tmdb_id", "secondary_year"}


def validate(kind, axis, v):
    """Mirror corpus.go axisValue so every emitted case loads unchanged."""
    if (axis in TV_ONLY and kind != "tv") or (axis in MOVIE_ONLY and kind != "movie"):
        raise Unsupported("axis-not-in-kind")
    if v is None:
        return None
    if axis in ("title", "air_date", "imdb_id", "source", "modifier", "group", "hash"):
        ok = isinstance(v, str) and v.strip() and {
            "air_date": lambda: re.fullmatch(r"\d{4}-\d{2}-\d{2}", v),
            "imdb_id": lambda: re.fullmatch(r"tt\d+", v),
            "modifier": lambda: v in MODIFIERS.values(),
            "source": lambda: re.fullmatch(r"[a-z0-9]+(_[a-z0-9]+)*", v),
        }.get(axis, lambda: True)()
    elif axis in ("year", "tmdb_id", "air_date_part", "resolution"):
        ok = type(v) is int and v >= 1 and (axis != "year" or kind != "movie" or 1800 <= v <= 2099)
    elif axis in ("full_season", "multi_season", "partial_season", "possible_special", "special", "rejected"):
        ok = isinstance(v, bool)
    elif axis in ("seasons", "episodes", "absolute_numbers"):
        ok = isinstance(v, list) and all(type(i) is int and i >= 0 for i in v) and len(set(v)) == len(v)
        v = sorted(v) if ok else v
    elif axis == "revision":  # mirrors corpus.go: a non-empty subset of the three fields
        ok = isinstance(v, dict) and v and set(v) <= {"real", "version", "is_repack"} \
            and all(isinstance(v[f], bool) if f == "is_repack" else type(v[f]) is int for f in v) \
            and v.get("real", 0) >= 0 and v.get("version", 1) >= 1 \
            and not (v.get("is_repack") is True and v.get("version", 2) < 2)
        v = dict(sorted(v.items())) if ok else v
    elif axis == "language_contains":  # a non-empty set; null or [] would assert nothing
        ok = isinstance(v, list) and v and all(isinstance(i, str) and i.strip() for i in v) \
            and len(set(v)) == len(v)
        v = sorted(v) if ok else v
    elif axis == "alternate_titles":  # ordered, as corpus.go compares it
        ok = isinstance(v, list) and all(isinstance(i, str) and i.strip() for i in v)
    elif axis in ("language", "hardcoded_subs", "editions"):
        ok = isinstance(v, list) and all(isinstance(i, str) and i.strip() for i in v) and len(set(v)) == len(v)
        v = sorted(v) if ok and axis != "editions" else v
    else:
        ok = False
    if not ok:
        raise Unsupported("invalid-for-schema")
    return v


# ------------------------------------------------------------ extraction

def slug(text):
    return re.sub(r"[^a-z0-9]+", "-", text.lower()).strip("-")


def decode(raw):
    """Parse text from raw blob bytes. Hashes are always taken over the raw bytes."""
    return raw.decode("utf-8").removeprefix("\ufeff").replace("\r\n", "\n")


def build_case(app, kind, facts, ref, source_id, case_id, source_ref):
    """(case or None, skip reason or None, unprojected, normalized) for one input's facts."""
    inputs = list(dict.fromkeys(f[0] for f in facts))
    if len(inputs) != 1 or not inputs[0]:
        return None, "no-assertions" if not inputs else "multiple-or-empty-inputs", Counter(), Counter()
    modes = {entry_mode(f[0]) for f in facts}
    if len(modes) != 1:  # one string read through two entries (path, folder, title)
        return None, "mixed-entries", Counter(), Counter()
    structure, attributes, unprojected, normalized = project(app, kind, facts, ref)
    if not structure and not attributes:
        return None, "no-projectable-assertion", unprojected, Counter()
    hints = {"search_kind": kind} if any(f[1] in CONTEXT_ENTRIES for f in facts) else {}
    if mode := modes.pop():
        hints["entry"] = mode
    case = {"id": case_id, "title": str(inputs[0]), "source": source_id, "source_ref": source_ref,
            "hints": hints}
    if structure:
        case["structure"] = structure
    if attributes:
        case["attributes"] = attributes
    return case, None, unprojected, normalized


def extract_file(app, path, raw, blob, ref):
    """Project one test file.

    Invariants: discovered_rows == emitted_rows + skipped rows, and generator_rows ==
    generator_emitted_rows + generator skipped rows. A generator row is emitted only when
    every title it expands to is emitted; it then contributes one case per title.
    """
    kind, text = APPS[app]["kind"], decode(raw)
    report = dict(path=path, blob=blob, raw_sha256=hashlib.sha256(raw).hexdigest(),
                  discovered_rows=0, emitted_rows=0, generator_declarations=0,
                  generator_rows=0, generator_emitted_rows=0, generator_cases=0,
                  commented_rows=len(re.findall(r"^\s*//\s*\[TestCase\(", text, re.M)),
                  skipped=Counter(), generator_skipped=Counter(), skipped_ids=[], unprojected=Counter(), normalized=Counter(),
                  axes=Counter())
    source_id, cases = f"{app}-{slug(Path(path).stem)}", []
    try:
        tokens = lex(text)
        found = list(methods_of(tokens))
        helper_ok = helper_fingerprint(tokens) == HELPER_FINGERPRINTS[app]
        rewrite_ok = ref.get("replace_unicode", False)
    except Unsupported as e:
        n = len(re.findall(r"^\s*\[TestCase\(", text, re.M))
        report["discovered_rows"] = n
        report["skipped"][f"unparsed-file:{e}"] += n
        return report, cases
    try:  # a malformed generator field never affects the inline rows
        fields = generator_fields(tokens)
    except Unsupported:  # its TestCaseSource declarations count as unresolved
        fields = {}
    for name, params, body, attrs in found:
        method_skip = next((f"{a[0][1].lower()}-method" for a in attrs if a[0][1] in ("Ignore", "Explicit", "Platform")), None)
        for attr in attrs:
            attr_name, line = attr[0][1], attr[0][2]
            if attr_name == "TestCaseSource":  # expanded from its field; counted separately
                report["generator_declarations"] += 1
                rows = fields.get(generator_source(attr))
                if rows is None:
                    report["generator_skipped"]["unresolved-generator-source"] += 1
                    continue
                for row_line, args in rows:
                    report["generator_rows"] += 1
                    if method_skip:
                        report["generator_skipped"][method_skip] += 1
                        continue
                    try:
                        if isinstance(args, Unsupported):
                            raise args
                        iterations = run_generated(app, body, bind(params, args), helper_ok, ref, rewrite_ok)
                    except Unsupported as e:
                        report["generator_skipped"][str(e)] += 1
                        continue
                    built, reason, unprojected, normalized = [], None, Counter(), Counter()
                    for n, facts in iterations:
                        case_id = f"{source_id}-l{row_line}" + (f"-i{n}" if n else "")
                        case, why, unp, norm = build_case(app, kind, facts, ref, source_id, case_id,
                                                          f"{path}:{row_line} {name}" + (f" #{n}" if n else ""))
                        unprojected.update(unp)
                        normalized.update(norm)
                        reason = reason or why
                        built.append(case)
                    report["unprojected"].update(unprojected)
                    if reason:  # all-or-nothing: upstream's row passes only if every title passes
                        report["generator_skipped"][reason] += 1
                        continue
                    report["normalized"].update(normalized)
                    for case in built:
                        report["axes"].update(list(case.get("structure", {})) + list(case.get("attributes", {})))
                    report["generator_emitted_rows"] += 1
                    report["generator_cases"] += len(built)
                    cases.extend(built)
                continue
            if attr_name != "TestCase":
                continue
            report["discovered_rows"] += 1
            row_id = f"{source_id}-l{line}"
            if method_skip:
                report["skipped"][method_skip] += 1
                report["skipped_ids"].append(dict(id=row_id, method=name, reason=method_skip))
                continue
            try:
                parts = split(attr[2:close_of(attr, 1)]) if len(attr) > 2 else []
                named = {p[0][1] for p in parts if len(p) > 1 and p[1][1] == "="}
                if named & SKIP_ROW_ARGS:
                    raise Unsupported("ignored-row")
                args = [literal(p) for p in parts if not (len(p) > 1 and p[1][1] == "=")]
                facts = run_method(app, body, bind(params, args), helper_ok, rewrite_ok)
            except Unsupported as e:
                report["skipped"][str(e)] += 1
                report["skipped_ids"].append(dict(id=row_id, method=name, reason=str(e)))
                continue
            case, reason, unprojected, normalized = build_case(app, kind, facts, ref, source_id, f"{source_id}-l{line}",
                                                               f"{path}:{line} {name}")
            report["unprojected"].update(unprojected)
            if reason:
                report["skipped"][reason] += 1
                report["skipped_ids"].append(dict(id=row_id, method=name, reason=reason))
                continue
            report["normalized"].update(normalized)
            report["axes"].update(list(case.get("structure", {})) + list(case.get("attributes", {})))
            report["emitted_rows"] += 1
            cases.append(case)
    if report["discovered_rows"] != report["emitted_rows"] + sum(report["skipped"].values()) or \
            report["generator_rows"] + report["generator_skipped"]["unresolved-generator-source"] != \
            report["generator_emitted_rows"] + sum(report["generator_skipped"].values()):
        raise SystemExit(f"{path}: row accounting mismatch")
    if len({c["id"] for c in cases}) != len(cases):
        raise SystemExit(f"{path}: ambiguous case ids")
    return report, cases


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True).stdout


class Pinned:
    """Reads only git objects reachable from the pinned commit, so working-tree edits are ignored."""

    def __init__(self, app, repo):
        self.rev, self.repo = APPS[app]["revision"], repo
        try:
            found = git(repo, "rev-parse", "--verify", f"{self.rev}^{{commit}}").decode().strip()
        except subprocess.CalledProcessError:
            found = None
        if found != self.rev:
            raise SystemExit(f"{app}: {repo} lacks commit {self.rev}")
        self.consulted = {}

    def blob(self, path):
        return git(self.repo, "rev-parse", f"{self.rev}:{path}").decode().strip()

    def raw(self, path):
        blob = self.blob(path)
        data = git(self.repo, "cat-file", "blob", blob)
        if hashlib.sha1(b"blob %d\0" % len(data) + data).hexdigest() != blob:
            raise SystemExit(f"{path}: object content does not match {blob}")
        return blob, data

    def record(self, path):
        blob, data = self.raw(path)
        self.consulted[path] = dict(path=path, blob=blob, raw_sha256=hashlib.sha256(data).hexdigest())
        return decode(data)


def read_reference(app, pinned):
    ref = {}
    if app == "sonarr":
        rendered, lits = render(lex(pinned.record("src/NzbDrone.Core/Qualities/Quality.cs")))
        found = list(re.finditer(
            r"static Quality (\w+)(?:=>|\{get\{return )new Quality\(#\d+,#(\d+),QualitySource\.(\w+),#(\d+)\)", rendered))
        ref["qualities"] = {m[1]: (m[3], lits[int(m[4])]) for m in found}
        ref["quality_names"] = {m[1]: lits[int(m[2])] for m in found}  # Quality.Name, for generated titles
        if not ref["qualities"] or any(src not in SONARR_SOURCES for src, _ in ref["qualities"].values()):
            raise SystemExit("sonarr: Quality.cs has an unexpected shape")
        episode, lits = render(lex(pinned.record("src/NzbDrone.Core/Tv/Episode.cs")))
        m = re.search(r"AIR_DATE_FORMAT=#(\d+)", episode)
        if not m or lits[int(m[1])] != "yyyy-MM-dd":
            raise SystemExit("sonarr: Episode.AIR_DATE_FORMAT has an unexpected shape")
        try:
            pinned.blob(XML_CLEANER)
        except subprocess.CalledProcessError:  # absent at the pin: the rewrite stays unsupported
            pass
        else:
            pinned.record(XML_CLEANER)
            ref["replace_unicode"] = pinned.consulted[XML_CLEANER]["raw_sha256"] == XML_CLEANER_SHA256
    else:
        rendered, lits = render(lex(pinned.record("src/NzbDrone.Core/Parser/QualityParser.cs")))
        m = re.search(r"enum Resolution\{([^}]*)\}", rendered)
        ref["resolutions"] = {"Unknown": 0}
        for item in (m[1].split(",") if m else []):
            if e := re.fullmatch(r"(\w+)=#(\d+)", item):
                ref["resolutions"][e[1]] = lits[int(e[2])]
        if len(ref["resolutions"]) < 2:
            raise SystemExit("radarr: Resolution enum has an unexpected shape")
        rendered, lits = render(lex(pinned.record("src/NzbDrone.Core/Qualities/Quality.cs")))
        found = list(re.finditer(r"static Quality (\w+)=>new Quality\(#\d+,#\d+,QualitySource\.(\w+),#(\d+)"
                                 r"(?:,Modifier\.(\w+))?\)", rendered))
        ref["qualities"] = {m[1]: (m[2], lits[int(m[3])], m[4] or "NONE") for m in found}
        if not ref["qualities"] or any(src not in RADARR_SOURCES or mod not in MODIFIERS or type(res) is not int
                                       for src, res, mod in ref["qualities"].values()):
            raise SystemExit("radarr: Quality.cs has an unexpected shape")
        for path in ("src/NzbDrone.Core/Qualities/QualitySource.cs", "src/NzbDrone.Core/Qualities/Modifier.cs"):
            rendered, _ = render(lex(pinned.record(path)))
            members = set(re.findall(r"(\w+)(?:=#\d+)?(?=[,}])", rendered.split("{", 2)[-1]))
            expected = set(RADARR_SOURCES if "Source" in path else MODIFIERS)
            if not expected <= members:
                raise SystemExit(f"radarr: {path} lacks expected members")
    return ref


def extract_app(app, repo):
    config, pinned = APPS[app], Pinned(app, repo)
    evidence = []
    for path in config["evidence"]:
        pinned.record(path)
        evidence.append(pinned.consulted.pop(path))
    ref = read_reference(app, pinned)
    reports, cases, ids = [], [], {}
    listing = git(repo, "ls-tree", "-r", "--name-only", pinned.rev, "--", TEST_DIR).decode().splitlines()
    for path in sorted(p for p in listing if p.endswith(".cs")):
        source_id = f"{app}-{slug(Path(path).stem)}"
        if source_id in ids:
            raise SystemExit(f"source id {source_id} is ambiguous: {ids[source_id]} and {path}")
        ids[source_id] = path
        blob, raw = pinned.raw(path)
        report, found = extract_file(app, path, raw, blob, ref)
        reports.append(report)
        cases.extend(found)
    return evidence, list(pinned.consulted.values()), reports, cases


def dump(value):
    return json.dumps(value, indent=2, ensure_ascii=False) + "\n"


def provenance(results):
    sources = []
    for app, (evidence, _, reports, _) in results.items():
        c = APPS[app]
        cited = "; ".join(f"{e['path']} blob {e['blob']} raw sha256 {e['raw_sha256']}" for e in evidence)
        for r in reports:
            if r["emitted_rows"] or r["generator_emitted_rows"]:
                sources.append(dict(
                    id=f"{app}-{slug(Path(r['path']).stem)}", origin="upstream", license=c["license"],
                    description=f"NUnit TestCase rows in {r['path']} (git blob {r['blob']}, raw sha256 "
                                f"{r['raw_sha256']}) projected by {EXTRACTOR_PATH} into the private corpus "
                                f"{c['corpus_id']}; fixture rows are not committed. License basis: {c['basis']} "
                                f"({cited}).",
                    repository=c["repository"], revision=c["revision"], path=r["path"],
                    license_url=f"{c['repository']}/blob/{c['revision']}/{c['license_path']}"))
    return dict(schema_version=SCHEMA_VERSION, sources=sorted(sources, key=lambda s: s["id"]))


COUNTERS = ("skipped", "generator_skipped", "unprojected", "normalized", "axes")
TOTALS = ("discovered_rows", "emitted_rows", "generator_declarations", "generator_rows", "generator_emitted_rows",
          "generator_cases", "commented_rows")


def manifest(results, corpora, extractor_sha):
    apps = {}
    for app, (evidence, consulted, reports, cases) in results.items():
        c = APPS[app]
        totals = Counter({k: sum(r[k] for r in reports) for k in TOTALS})
        totals["skipped_rows"] = sum(sum(r["skipped"].values()) for r in reports)
        totals["generator_skipped_rows"] = sum(sum(r["generator_skipped"].values()) for r in reports)
        merged = {k: sum((r[k] for r in reports), Counter()) for k in COUNTERS}
        files = [{**{k: r[k] for k in ("path", "blob", "raw_sha256") + TOTALS},
                  "skipped_rows": sum(r["skipped"].values()),
                  "generator_skipped_rows": sum(r["generator_skipped"].values()),
                  "skipped_row_ids": sorted(r["skipped_ids"], key=lambda e: int(e["id"].rsplit("-l", 1)[1])),
                  **{k: dict(sorted(r[k].items())) for k in COUNTERS if k != "axes"}} for r in reports]
        apps[app] = dict(repository=c["repository"], revision=c["revision"], license=c["license"],
                         license_basis=c["basis"], license_evidence=evidence, declarations_consulted=consulted,
                         corpus=dict(file=c["corpus_file"], id=c["corpus_id"], kind=c["kind"], cases=len(cases),
                                     sha256=hashlib.sha256(corpora[app].encode()).hexdigest()),
                         totals=dict(sorted(totals.items())),
                         **{k: dict(sorted(v.items())) for k, v in merged.items()}, files=files)
    return dict(format="bonnyread-arr-export-manifest", format_version=1,
                extractor=dict(path=EXTRACTOR_PATH, sha256=extractor_sha), apps=apps)


def summary(data):
    order = lambda kv: (-kv[1], kv[0])
    lines = []
    for app, info in data["apps"].items():
        t = info["totals"]
        lines += [f"### {app} `{info['revision']}`", "",
                  f"Corpus `{info['corpus']['id']}` ({info['corpus']['kind']}), {info['corpus']['cases']} cases, "
                  f"sha256 `{info['corpus']['sha256']}`.", "",
                  "| Inline rows discovered | Emitted | Skipped | Commented-out rows (not discovered) |",
                  "| ---: | ---: | ---: | ---: |",
                  f"| {t['discovered_rows']} | {t['emitted_rows']} | {t['skipped_rows']} | {t['commented_rows']} |", "",
                  "| TestCaseSource declarations | Generator rows | Emitted rows | Emitted cases | Skipped rows |",
                  "| ---: | ---: | ---: | ---: | ---: |",
                  f"| {t['generator_declarations']} | {t['generator_rows']} | {t['generator_emitted_rows']} | "
                  f"{t['generator_cases']} | {t['generator_skipped_rows']} |", "",
                  "| File | Git blob | Discovered | Emitted | Skipped | Generator rows | Generator cases |",
                  "| --- | --- | ---: | ---: | ---: | ---: | ---: |"]
        lines += [f"| `{Path(f['path']).name}` | `{f['blob']}` | {f['discovered_rows']} | {f['emitted_rows']} | "
                  f"{f['skipped_rows']} | {f['generator_rows']} | {f['generator_cases']} |" for f in info["files"]]
        for title, key in (("Axis", "axes"), ("Row skip reason", "skipped"),
                           ("Generator row skip reason", "generator_skipped"),
                           ("Unprojected recognised assertion (all rows)", "unprojected"),
                           ("Absence normalization in emitted rows", "normalized")):
            lines += ["", f"| {title} | Count |", "| --- | ---: |"]
            lines += [f"| `{k}` | {v} |" for k, v in sorted(info[key].items(), key=order)]
        lines.append("")
    return "\n".join(lines)


def main(argv=None):
    p = argparse.ArgumentParser(description="Project pinned Arr NUnit parser tests into Bonnyread corpora.")
    p.add_argument("--sonarr", type=Path, required=True)
    p.add_argument("--radarr", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True, help="private output directory outside the repository")
    p.add_argument("--provenance", type=Path, help="write the Provenance v1 manifest here")
    p.add_argument("--check-provenance", type=Path, help="exit 1 if this file differs from the generated one")
    args = p.parse_args(argv)
    checkout = Path(__file__).resolve().parents[3]
    if args.out.resolve().is_relative_to(checkout):
        p.error("--out must be outside the Bonnyread checkout")
    results = {"sonarr": extract_app("sonarr", args.sonarr), "radarr": extract_app("radarr", args.radarr)}
    corpora = {app: dump(dict(schema_version=SCHEMA_VERSION, id=APPS[app]["corpus_id"], kind=APPS[app]["kind"],
                              cases=cases)) for app, (_, _, _, cases) in results.items()}
    data = manifest(results, corpora, hashlib.sha256(Path(__file__).read_bytes()).hexdigest())
    generated = dump(provenance(results))
    args.out.mkdir(parents=True, exist_ok=True)
    for app, text in corpora.items():
        (args.out / APPS[app]["corpus_file"]).write_text(text, encoding="utf-8")
    (args.out / "arr-manifest.json").write_text(dump(data), encoding="utf-8")
    (args.out / "arr-summary.md").write_text(summary(data), encoding="utf-8")
    if args.provenance:
        args.provenance.write_text(generated, encoding="utf-8")
    for app, info in data["apps"].items():
        t = info["totals"]
        print(f"{app}: emitted {t['emitted_rows']} of {t['discovered_rows']} rows ({t['skipped_rows']} skipped), "
              f"{t['generator_emitted_rows']} of {t['generator_rows']} generator rows ({t['generator_cases']} cases); "
              f"corpus sha256 {info['corpus']['sha256']}", file=sys.stderr)
    if args.check_provenance and args.check_provenance.read_text(encoding="utf-8") != generated:
        print(f"{args.check_provenance} is stale", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
