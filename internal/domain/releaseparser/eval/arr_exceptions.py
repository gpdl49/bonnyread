#!/usr/bin/env python3
"""Write the reviewed-exception register for pinned Arr parser-test rows the export skips.

Usage (the manifest comes from a private export, see testdata/release-parser/README.md):
  python3 -I -B internal/domain/releaseparser/eval/arr_exceptions.py <export>/arr-manifest.json \
      testdata/release-parser/arr-exceptions.json

Every skipped inline row and every unprojected assertion reason in the export manifest
must fall in one reviewed class below, or the script fails and names the row. The register
holds only case IDs, upstream paths and line numbers, method names, reason labels and the
review text: no fixture inputs, expectations or upstream expressions (D24). The floor tests
compare the register with each private export, so a new skip or a stale entry fails CI.
"""
import json
import sys
from pathlib import Path

sys.dont_write_bytecode = True

REVIEWED = "2026-12-25"
DISPOSITIONS = ("out-of-scope", "no-corpus-axis", "spec-excluded", "covered-elsewhere", "deferred")

# class -> (disposition, rationale). Reviewed by hand against the pinned test bodies.
CLASSES = {
    "iso-code-lookup": (
        "out-of-scope",
        "IsoLanguages.Find maps two- and three-letter ISO codes to Arr's language enum. Bonnyread "
        "stores ISO 639 codes directly (EVL-035), so there is no enum lookup to mirror, and the "
        "fixture reads no release name."),
    "title-normalisation": (
        "out-of-scope",
        "CleanSeriesTitle, NormalizeTitle and NormalizeEpisodeTitle build matching keys for "
        "series, movie and episode-title lookup. That is identification, not release-name "
        "structure, and the corpus has no axis for a matching key."),
    "cleaned-title-comparison": (
        "deferred",
        "The assertion compares the parsed title with the expected title after Arr's "
        "CleanSeriesTitle or CleanMovieTitle has been applied to both, and Sonarr's rows read "
        "the search-time ParseSeriesName entry. The exact title axis cannot express a "
        "comparison modulo a normaliser without porting that normaliser; exact titles stay "
        "measured on the title axis of both corpora."),
    "url-slug": (
        "out-of-scope",
        "Radarr's slug helper builds URL slugs from titles. It is not release-name parsing and "
        "has no corpus axis."),
    "scene-checker": (
        "no-corpus-axis",
        "SceneChecker decides whether a name looks like a scene release name, for import and "
        "renaming decisions. The corpus has no axis for that judgement."),
    "subtitle-filename-language": (
        "out-of-scope",
        "ParseSubtitleLanguage and ParseSubtitleLanguageInformation read sidecar subtitle file "
        "names (language tags, forced, hearing impaired). SUB-003 assigns that to import's "
        "sidecar indexing, not to release-name parsing."),
    "quality-detection-source": (
        "no-corpus-axis",
        "The row asserts only QualityDetectionSource (name, extension or unknown), Arr's record of "
        "where a quality came from. The corpus measures the resulting source and resolution, "
        "which other rows assert."),
    "original-language-sentinel": (
        "spec-excluded",
        "The row asserts Original as a parsed language, with an exact language count. EVL-035 "
        "allows Original only as a condition and profile sentinel; a parse result never "
        "reports it."),
    "regional-language": (
        "deferred",
        "The row asserts Latin American Spanish, Brazilian Portuguese or Flemish. The corpus "
        "language vocabulary is ISO 639-1 plus Unknown, and the runtime folds these into es, "
        "pt and nl. EVL-035 allows region codes (es-419, pt-BR); projecting them needs a "
        "regional parse vocabulary in the runtime parsers and the language conditions."),
    "language-axis-poisoned": (
        "deferred",
        "A language assertion in an emitted row names Original or a regional language beside "
        "ISO languages, so the whole language axis of that row is dropped (see "
        "original-language-sentinel and regional-language); the row keeps its other axes."),
    "wall-clock-dates": (
        "covered-elsewhere",
        "The input is built from the current date in a loop, so no static input exists. Future "
        "and implausibly old air dates are covered by the synthetic TV parser test "
        "TestParseRejectsAmbiguousAndFutureDates."),
    "random-input": (
        "covered-elsewhere",
        "The input is random. Rejection of fixed junk names is measured by the projected "
        "CrapParserFixture rows, and robustness on arbitrary input by FuzzTVParse and "
        "FuzzMovieParse."),
    "no-assertion": (
        "covered-elsewhere",
        "The row only calls the parser and asserts that it does not throw. FuzzTVParse covers "
        "that the runtime never panics on arbitrary input."),
    "parsing-service": (
        "out-of-scope",
        "GetEpisodes maps a parse result to library episodes through mocked series and episode "
        "services (scene numbering). That is identification and search, not the parser."),
    "season-title-helper": (
        "no-corpus-axis",
        "ParseSeasonTitle is Sonarr's helper that names season packs for its decision engine; "
        "its rows assert its own result object, including null results. Bonnyread has no such "
        "entry and the corpus has no axis for it."),
    "unaxed-property": (
        "no-corpus-axis",
        "The row asserts only properties without a corpus axis (ReleaseTitle, "
        "SeriesTitleInfo.AllTitles, a raw hardcoded-subtitle token, NormalizeImdbId), so "
        "nothing projects."),
    "path-shape": (
        "deferred",
        "The row builds its path with Path.Combine or asserts through an array length, which "
        "the exporter does not evaluate. The path entry is measured by the 31 projected Sonarr "
        "path rows."),
    "ambiguous-single-or-default": (
        "no-corpus-axis",
        "SingleOrDefault() == 0 holds for both an empty list and the list [0]. The list axes are "
        "exact, so neither can be asserted; the rows keep their other axes."),
    "implied-not-null": (
        "covered-elsewhere",
        "A NotBeNull or NotBeEmpty check on a parse result. The implied.accepted floor count "
        "scores acceptance for every context case."),
    "unaxed-assertion": (
        "no-corpus-axis",
        "An assertion on a property with no corpus axis inside an emitted row (season extras, "
        "season titles, split episodes, season parts, special absolute numbers, detection "
        "sources, AllTitles, TitleWithoutYear, ReleaseTitle). The row keeps its other axes."),
}

# (file name, method) -> class. A method maps the same way in both apps.
METHODS = {
    ("AbsoluteEpisodeNumberParserFixture.cs", "should_handle_ambiguously_named_anime_files_in_batch_release"): "path-shape",
    ("PathParserFixture.cs", "should_parse_multi_episode_from_path"): "path-shape",
    ("CrapParserFixture.cs", "should_not_parse_random"): "random-input",
    ("DailyEpisodeParserFixture.cs", "should_not_accept_ancient_daily_series"): "wall-clock-dates",
    ("DailyEpisodeParserFixture.cs", "should_not_accept_future_dates"): "wall-clock-dates",
    ("LanguageParserFixture.cs", "should_add_original_language_and_english_to_german_release_with_ml_tag"):
        "original-language-sentinel",
    ("LanguageParserFixture.cs", "should_add_original_language_to_german_release_with_dl_tag"):
        "original-language-sentinel",
    ("LanguageParserFixture.cs", "should_parse_original_title_from_release_name"): "original-language-sentinel",
    ("LanguageParserFixture.cs", "should_parse_language_flemish"): "regional-language",
    ("LanguageParserFixture.cs", "should_parse_language_portuguese_brazil"): "regional-language",
    ("LanguageParserFixture.cs", "should_parse_language_brazilian_portuguese"): "regional-language",
    ("LanguageParserFixture.cs", "should_parse_language_spanish_latino"): "regional-language",
    ("LanguageParserFixture.cs", "should_not_parse_false_title"): "subtitle-filename-language",
    ("LanguageParserFixture.cs", "should_parse_subtitle_language"): "subtitle-filename-language",
    ("LanguageParserFixture.cs", "should_parse_subtitle_language_english"): "subtitle-filename-language",
    ("LanguageParserFixture.cs", "should_parse_subtitle_language_unknown"): "subtitle-filename-language",
    ("LanguageParserFixture.cs", "should_parse_title_and_tags"): "subtitle-filename-language",
    ("ParserFixture.cs", "should_clean_up_invalid_path_characters"): "no-assertion",
    ("ParserFixture.cs", "should_parse_multiple_series_titles"): "unaxed-property",
    ("ParserFixture.cs", "should_parse_releasetitle"): "unaxed-property",
    ("ParserFixture.cs", "should_parse_hardcoded_subs"): "unaxed-property",
    ("ParserFixture.cs", "should_normalize_imdbid"): "unaxed-property",
    ("ParserFixture.cs", "should_parse_quality_from_extension"): "quality-detection-source",
    ("ParserFixture.cs", "should_parse_series_name"): "cleaned-title-comparison",
    ("UrlFixture.cs", "should_not_parse_url_in_name"): "cleaned-title-comparison",
}
# Whole files whose every skipped row falls in one class.
FILES = {
    "IsoLanguagesFixture.cs": "iso-code-lookup",
    "NormalizeSeriesTitleFixture.cs": "title-normalisation",
    "NormalizeTitleFixture.cs": "title-normalisation",
    "NormalizeEpisodeTitleFixture.cs": "title-normalisation",
    "SlugParserFixture.cs": "url-slug",
    "SceneCheckerFixture.cs": "scene-checker",
    "GetEpisodesFixture.cs": "parsing-service",
    "SeasonTitleParserFixture.cs": "season-title-helper",
    "QualityParserFixture.cs": "quality-detection-source",
}


def unprojected_class(reason):
    if reason.startswith("ambiguous-single-or-default-zero:"):
        return "ambiguous-single-or-default"
    if reason == "axis-poisoned:language":
        return "language-axis-poisoned"
    if reason == "language-without-iso639-1:Original":
        return "original-language-sentinel"
    if reason.startswith("language-without-iso639-1:"):
        return "regional-language"
    if reason == "implied-not-null-check":
        return "implied-not-null"
    if reason.startswith("no-corpus-axis:") or reason == "hardcoded-subs-raw-token":
        return "unaxed-assertion"
    return None


def build(manifest):
    apps, unreviewed = {}, []
    for app, info in manifest["apps"].items():
        files = {}
        for f in info["files"]:
            name = Path(f["path"]).name
            rows = []
            for row in f["skipped_row_ids"]:
                cls = METHODS.get((name, row["method"])) or FILES.get(name)
                if cls is None:
                    unreviewed.append(f"{app} {row['id']} {row['method']} ({row['reason']})")
                    continue
                line = int(row["id"].rsplit("-l", 1)[1])
                rows.append(dict(id=row["id"], line=line, method=row["method"], reason=row["reason"], **{"class": cls}))
            if rows:
                files[f["path"]] = rows
        unprojected = {}
        for reason, count in sorted(info["unprojected"].items()):
            cls = unprojected_class(reason)
            if cls is None:
                unreviewed.append(f"{app} unprojected {reason}")
                continue
            unprojected[reason] = {"count": count, "class": cls}
        apps[app] = dict(repository=info["repository"], revision=info["revision"],
                         corpus_sha256=info["corpus"]["sha256"],
                         skipped_rows=info["totals"]["skipped_rows"],
                         generator_skipped_rows=info["totals"]["generator_skipped_rows"],
                         files=files, unprojected=unprojected)
    if unreviewed:
        raise SystemExit("unreviewed skips:\n  " + "\n  ".join(unreviewed))
    used = {r["class"] for a in apps.values() for rows in a["files"].values() for r in rows} | \
           {u["class"] for a in apps.values() for u in a["unprojected"].values()}
    return dict(
        format="bonnyread-arr-exceptions", format_version=1, reviewed=REVIEWED,
        extractor=manifest["extractor"],
        note="Reviewed exceptions for every pinned Sonarr and Radarr parser-test row the export skips and "
             "every recognised assertion it does not project. Upstream references are <path>#L<line> at "
             "each app's revision. No fixture inputs or expectations are recorded (D24).",
        classes={k: {"disposition": d, "rationale": r} for k, (d, r) in CLASSES.items() if k in used},
        apps=apps)


def dump(data):
    """Indented JSON with one skipped row per line, so reviews diff row by row."""
    rows = {}
    for a in data["apps"].values():
        for path, items in a["files"].items():
            a["files"][path] = [rows.setdefault(f"@row{len(rows)}", r) and f"@row{len(rows) - 1}" for r in items]
    text = json.dumps(data, indent=2, ensure_ascii=False) + "\n"
    for key, row in rows.items():
        text = text.replace(f'"{key}"', json.dumps(row, ensure_ascii=False), 1)
    return text


def main(argv=None):
    args = sys.argv[1:] if argv is None else argv
    if len(args) != 2:
        raise SystemExit(__doc__)
    assert all(d in DISPOSITIONS for d, _ in CLASSES.values())
    data = build(json.loads(Path(args[0]).read_text(encoding="utf-8")))
    Path(args[1]).write_text(dump(data), encoding="utf-8")
    total = sum(sum(len(r) for r in a["files"].values()) for a in data["apps"].values())
    print(f"{total} reviewed skipped rows in {len(data['classes'])} classes")


if __name__ == "__main__":
    main()
