"""Synthetic tests for arr_export.py.

Run from the repository root:
  python3 -I -B -m unittest discover -s internal/domain/releaseparser/eval -p 'arr_export_test.py'

Every C# snippet here is original and written for these tests. None is copied from
Sonarr or Radarr. Each test builds a throwaway git repository shaped like a pinned
checkout.
"""
import contextlib
import copy
import io
import importlib.util
import json
import subprocess
import tempfile
import unittest
from pathlib import Path

SPEC = importlib.util.spec_from_file_location("arr_export", Path(__file__).resolve().parent.parent / "arr_export.py")
ax = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(ax)

TESTS = "src/NzbDrone.Core.Test/ParserTests/"
SONARR_SUPPORT = {
    "LICENSE.md": "license text\n", "COPYRIGHT.md": "or (at your option) any later version\n",
    "README.md": "readme\n",
    "src/NzbDrone.Core/Tv/Episode.cs": 'class Episode { public const string AIR_DATE_FORMAT = "yyyy-MM-dd"; }\n',
    "src/NzbDrone.Core/Qualities/Quality.cs": (
        "class Quality {\n"
        ' public static Quality Unknown => new Quality(0, "Unknown", QualitySource.Unknown, 0);\n'
        ' public static Quality WEBDL720p => new Quality(5, "WEBDL-720p", QualitySource.Web, 720);\n'
        ' public static Quality Bluray1080pRemux => new Quality(20, "Bluray-1080p Remux", QualitySource.BlurayRaw, 1080);\n'
        "}\n"),
}
RADARR_SUPPORT = {
    "LICENSE": "license text\n", "README.md": "readme\n",
    "src/NzbDrone.Core/Parser/QualityParser.cs": "enum Resolution { Unknown, R720p = 720, R1080p = 1080 }\n",
    "src/NzbDrone.Core/Qualities/QualitySource.cs":
        "enum QualitySource { UNKNOWN = 0, CAM, TELESYNC, TELECINE, WORKPRINT, DVD, TV, WEBDL, WEBRIP, BLURAY }\n",
    "src/NzbDrone.Core/Qualities/Modifier.cs": "enum Modifier { NONE = 0, REGIONAL, SCREENER, RAWHD, BRDISK, REMUX }\n",
    "src/NzbDrone.Core/Qualities/Quality.cs": (
        "class Quality {\n"
        ' public static Quality Unknown => new Quality(0, "Unknown", QualitySource.UNKNOWN, 0);\n'
        ' public static Quality DVD => new Quality(2, "DVD", QualitySource.DVD, 0);\n'
        ' public static Quality WEBDL720p => new Quality(5, "WEBDL-720p", QualitySource.WEBDL, 720);\n'
        ' public static Quality Remux1080p => new Quality(30, "Remux-1080p", QualitySource.BLURAY, 1080, Modifier.REMUX);\n'
        "}\n"),
}
RADARR_HELPER = """
        private void ParseAndVerifyQuality(string title, QualitySource source, bool proper, Resolution resolution, Modifier modifier = Modifier.NONE)
        {
            var result = QualityParser.ParseQuality(title);
            if (resolution != Resolution.Unknown) { result.Quality.Resolution.Should().Be((int)resolution); }
            result.Quality.Source.Should().Be(source);
            if (modifier != Modifier.NONE) { result.Quality.Modifier.Should().Be(modifier); }
            result.Revision.Version.Should().Be(proper ? 2 : 1);
        }
"""


def fixture(body):
    return "namespace T\n{\n    public class F\n    {\n" + body + "\n    }\n}\n"


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True, text=True).stdout.strip()


class ExtractorTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.saved = copy.deepcopy(ax.APPS), dict(ax.HELPER_FINGERPRINTS)
        self.addCleanup(self.restore)

    def restore(self):
        ax.APPS.clear()
        ax.APPS.update(self.saved[0])
        ax.HELPER_FINGERPRINTS.clear()
        ax.HELPER_FINGERPRINTS.update(self.saved[1])

    def test_refuses_to_write_private_corpus_inside_checkout(self):
        checkout = Path(ax.__file__).resolve().parents[3]
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr), self.assertRaises(SystemExit) as result:
            ax.main(["--sonarr", "missing", "--radarr", "missing", "--out", str(checkout / "export")])
        self.assertEqual(result.exception.code, 2)
        self.assertIn("--out must be outside the Bonnyread checkout", stderr.getvalue())

    def repo(self, app, tests, support=None):
        root = Path(self.tmp.name) / app
        files = {**(SONARR_SUPPORT if app == "sonarr" else RADARR_SUPPORT), **(support or {}),
                 **{TESTS + name: text for name, text in tests.items()}}
        for path, text in files.items():
            (root / path).parent.mkdir(parents=True, exist_ok=True)
            (root / path).write_text(text)
        git(root.parent, "init", "-q", str(root))
        git(root, "add", "-A")
        git(root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "fixture")
        ax.APPS[app]["revision"] = git(root, "rev-parse", "HEAD")
        return root

    def run_app(self, app, tests, support=None):
        evidence, consulted, reports, cases = ax.extract_app(app, self.repo(app, tests, support))
        return {c["id"]: c for c in cases}, reports[0], consulted

    def test_direct_tv_numbering_and_exact_list_rules(self):
        cases, report, _ = self.run_app("sonarr", {"A.cs": fixture("""
        [TestCase("Brass.Lantern.S02E05.720p", "Brass Lantern", 2, 5)]
        public void exact(string postTitle, string title, int season, int episode)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            result.Should().NotBeNull();
            result.SeriesTitle.Should().Be(title);
            result.SeasonNumber.Should().Be(season);
            result.EpisodeNumbers.Should().HaveCount(1);
            result.EpisodeNumbers.First().Should().Be(episode);
            result.AbsoluteEpisodeNumbers.Should().BeEmpty();
            result.FullSeason.Should().BeFalse();
        }

        [TestCase("Kettle.Point.S01E09", 9)]
        public void first_only(string postTitle, int episode)
        {
            Parser.Parser.ParseTitle(postTitle).EpisodeNumbers.First().Should().Be(episode);
            Parser.Parser.ParseTitle(postTitle).FullSeason.Should().BeFalse();
        }
        """)})
        exact = cases[f"sonarr-a-l{report_line(self, 'Brass.Lantern')}"]
        self.assertEqual(exact["structure"], {"absolute_numbers": [], "episodes": [5], "full_season": False,
                                              "seasons": [2], "title": "Brass Lantern"})
        self.assertEqual(exact["hints"], {"search_kind": "tv"})
        first_only = [c for c in cases.values() if c["title"].startswith("Kettle")][0]
        self.assertNotIn("episodes", first_only["structure"])  # First() without Count == 1 is not exact
        self.assertEqual(report["unprojected"]["partial-list-assertion:episodes"], 1)

    CONTAINS_FIXTURE = fixture("""
        [TestCase("Orchard.S01E01.FRENCH")]
        public void contains_only(string postTitle)
        {
            var result = LanguageParser.ParseLanguages(postTitle);
            result.Should().Contain(Language.French);
        }

        [TestCase("Orchard.S01E02.GERMAN")]
        public void exact_single(string postTitle)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            result.Languages.Count.Should().Be(1);
            result.Languages.Should().Contain(Language.German);
        }

        [TestCase("Orchard.S01E03.FRENCH.ENGLISH")]
        public void two_members(string postTitle)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            result.Languages.Should().Contain(Language.French);
            result.Languages.Should().Contain(Language.English);
            result.Languages.Should().Contain(Language.French);
        }

        [TestCase("Orchard.S01E04.UNTAGGED")]
        public void unknown_member(string postTitle)
        {
            var result = LanguageParser.ParseLanguages(postTitle);
            result.Should().Contain(Language.Unknown);
        }

        [TestCase("Orchard.S01E05.FRENCH.ITALIAN")]
        public void first_and_member(string postTitle)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            result.Languages.First().Should().Be(Language.French);
            result.Languages.Should().Contain(Language.Italian);
            result.FullSeason.Should().BeFalse();
        }

        [TestCase("Orchard.S01E06.KLINGON")]
        public void member_without_iso_code(string postTitle)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            result.Languages.Should().Contain(Language.French);
            result.Languages.Should().Contain(Language.Klingon);
            result.FullSeason.Should().BeFalse();
        }
        """)

    def test_contains_only_language_projects_language_contains(self):
        cases, report, _ = self.run_app("sonarr", {"L.cs": self.CONTAINS_FIXTURE})
        got = {c["title"]: c.get("attributes") for c in cases.values()}
        self.assertEqual(got, {
            "Orchard.S01E01.FRENCH": {"language_contains": ["fr"]},
            "Orchard.S01E02.GERMAN": {"language": ["de"]},  # a count makes the set exact
            "Orchard.S01E03.FRENCH.ENGLISH": {"language_contains": ["en", "fr"]},
            "Orchard.S01E04.UNTAGGED": {"language_contains": ["Unknown"]},
            "Orchard.S01E05.FRENCH.ITALIAN": None,  # First() alongside Contain stays on the exact rules
            "Orchard.S01E06.KLINGON": None,  # one unrepresentable member poisons the axis
        })
        self.assertNotIn("contains-only:language", report["unprojected"])
        self.assertEqual(report["unprojected"]["partial-list-assertion:language"], 2)
        self.assertEqual(report["unprojected"]["language-without-iso639-1:Klingon"], 1)
        self.assertEqual(report["unprojected"]["axis-poisoned:language"], 1)
        self.assertEqual(report["axes"]["language_contains"], 3)
        self.assertEqual(report["skipped"], {})

    def test_radarr_contains_only_language_projects_language_contains(self):
        cases, report, _ = self.run_app("radarr", {"L.cs": fixture("""
        [TestCase("Willow.Bend.2003.FRENCH.ENGLISH")]
        public void two_members(string postTitle)
        {
            var result = Parser.Parser.ParseMovieTitle(postTitle);
            result.Languages.Should().Contain(Language.French);
            result.Languages.Should().Contain(Language.English);
        }
        """)})
        (case,) = cases.values()
        self.assertEqual(case["attributes"], {"language_contains": ["en", "fr"]})
        self.assertEqual(case["hints"], {"search_kind": "movie"})
        self.assertEqual(report["axes"]["language_contains"], 1)

    def test_contains_apps_gate_projection(self):
        ax.CONTAINS_APPS.discard("sonarr")
        self.addCleanup(ax.CONTAINS_APPS.add, "sonarr")
        cases, report, _ = self.run_app("sonarr", {"L.cs": self.CONTAINS_FIXTURE})
        self.assertEqual([c["attributes"] for c in cases.values() if "attributes" in c], [{"language": ["de"]}])
        self.assertEqual(report["unprojected"]["contains-only:language"], 1 + 3 + 1)
        self.assertEqual(report["skipped"], {"no-projectable-assertion": 3})

    REJECTION_FIXTURE = fixture("""
        [TestCase("Lantern Marsh Notes")]
        [TestCase("qz7Kd0aVvB3nX")]
        public void rejected(string title)
        {
            Parser.Parser.ParseTitle(title).Should().BeNull();
            ExceptionVerification.IgnoreWarns();
        }

        [TestCase("Lantern.Marsh.S01E01")]
        public void accepted(string title)
        {
            Parser.Parser.ParseTitle(title).Should().NotBeNull();
        }

        [TestCase("Lantern.Marsh.S01E02", "Lantern Marsh")]
        public void bound_not_null_stays_neutral(string postTitle, string title)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            result.Should().NotBeNull();
            result.SeriesTitle.Should().Be(title);
        }

        [TestCase("Lantern.Marsh.S01E03", "Lantern Marsh")]
        public void null_beside_property(string postTitle, string title)
        {
            Parser.Parser.ParseTitle(postTitle).Should().BeNull();
            Parser.Parser.ParseTitle(postTitle).SeriesTitle.Should().Be(title);
        }

        [TestCase("Lantern.Marsh.S01E04")]
        public void null_and_not_null(string title)
        {
            Parser.Parser.ParseTitle(title).Should().BeNull();
            Parser.Parser.ParseTitle(title).Should().NotBeNull();
        }

        [TestCase("Lantern.Marsh.S01E05.720p")]
        public void attribute_parser_null_is_not_a_rejection(string title)
        {
            QualityParser.ParseQuality(title).Should().BeNull();
        }
        """)

    def test_whole_result_null_checks_project_rejected(self):
        cases, report, _ = self.run_app("sonarr", {"R.cs": self.REJECTION_FIXTURE})
        got = {c["title"]: (c.get("structure"), c.get("attributes"), c["hints"]) for c in cases.values()}
        tv = {"search_kind": "tv"}
        self.assertEqual(got, {
            "Lantern Marsh Notes": ({"rejected": True}, None, tv),
            "qz7Kd0aVvB3nX": ({"rejected": True}, None, tv),
            "Lantern.Marsh.S01E01": ({"rejected": False}, None, tv),
            "Lantern.Marsh.S01E02": ({"title": "Lantern Marsh"}, None, tv),  # earlier shape unchanged
        })
        # A rejection beside any other assertion on the input (a property, or a not-null
        # check) drops all of them, two facts per row; an attribute parser's null is no rejection.
        self.assertEqual(report["unprojected"]["conflicting-assertions:rejected"], 2 + 2)
        self.assertEqual(report["unprojected"]["no-corpus-axis:quality."], 1)
        self.assertNotIn("rejection-or-whole-result", report["unprojected"])
        self.assertEqual(report["skipped"], {"no-projectable-assertion": 3})
        self.assertEqual(report["axes"]["rejected"], 3)

    def test_radarr_rejection_projects_rejected_in_title_and_folder_mode(self):
        cases, report, _ = self.run_app("radarr", {"R.cs": fixture("""
        [TestCase("Heron Gate Draft")]
        public void rejected(string title)
        {
            Parser.Parser.ParseMovieTitle(title).Should().BeNull();
        }

        [TestCase("Heron Gate Draft")]
        public void folder(string title)
        {
            Parser.Parser.ParseMovieTitle(title, true).Should().BeNull();
        }

        [TestCase("Heron Gate Draft")]
        public void folder_flag_variable(string title)
        {
            Parser.Parser.ParseMovieTitle(title, isDir).Should().BeNull();
        }

        [TestCase("Heron Gate Draft 2001")]
        public void title_and_folder(string title)
        {
            Parser.Parser.ParseMovieTitle(title).Year.Should().Be(2001);
            Parser.Parser.ParseMovieTitle(title, true).Year.Should().Be(2001);
        }
        """)})
        got = {c["id"].removeprefix("radarr-r-"): (c["structure"], c["hints"]) for c in cases.values()}
        self.assertEqual(got, {
            "l6": ({"rejected": True}, {"search_kind": "movie"}),
            "l12": ({"rejected": True}, {"search_kind": "movie", "entry": "folder"}),
        })
        self.assertFalse(any("attributes" in c for c in cases.values()))
        # Only a literal true flag is a folder-mode entry; one string read through two
        # entries is skipped, as for paths.
        self.assertEqual(report["skipped"], {"unsupported-subject": 1, "mixed-entries": 1})

    def test_rejection_apps_gate_projection(self):
        ax.REJECTION_APPS.discard("sonarr")
        self.addCleanup(ax.REJECTION_APPS.add, "sonarr")
        cases, report, _ = self.run_app("sonarr", {"R.cs": self.REJECTION_FIXTURE})
        # Without the gate a null check is only counted, so the property beside it projects.
        self.assertEqual({c["title"]: c["structure"] for c in cases.values()},
                         {"Lantern.Marsh.S01E02": {"title": "Lantern Marsh"},
                          "Lantern.Marsh.S01E03": {"title": "Lantern Marsh"}})
        self.assertEqual(report["unprojected"]["rejection-or-whole-result"], 2 + 1 + 1)
        self.assertEqual(report["unprojected"]["implied-not-null-check"], 2)
        self.assertNotIn("rejected", report["axes"])

    def test_replace_unicode_rewrite_needs_the_audited_cleaner(self):
        body = fixture("""
        [TestCase("Quiet Fen \\u0001- 07\\uD83D\\uDE00", "Quiet Fen", 7)]
        public void rewritten(string postTitle, string title, int absolute)
        {
            postTitle = XmlCleaner.ReplaceUnicode(postTitle);
            var result = Parser.Parser.ParseTitle(postTitle);
            result.SeriesTitle.Should().Be(title);
            result.AbsoluteEpisodeNumbers.Single().Should().Be(absolute);
        }

        [TestCase("Quiet Fen - 08", "Quiet Fen")]
        public void rewritten_after_parse(string postTitle, string title)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            postTitle = XmlCleaner.ReplaceUnicode(postTitle);
            result.SeriesTitle.Should().Be(title);
        }
        """)
        cleaner = {ax.XML_CLEANER: "static class XmlCleaner { /* original stand-in */ }\n"}
        saved = ax.XML_CLEANER_SHA256
        self.addCleanup(setattr, ax, "XML_CLEANER_SHA256", saved)
        for audited in (False, True):
            with self.subTest(audited=audited):
                self.tmp = tempfile.TemporaryDirectory()
                self.addCleanup(self.tmp.cleanup)
                ax.XML_CLEANER_SHA256 = (__import__("hashlib").sha256(cleaner[ax.XML_CLEANER].encode()).hexdigest()
                                         if audited else saved)
                cases, report, consulted = self.run_app("sonarr", {"R.cs": body}, cleaner)
                self.assertIn(ax.XML_CLEANER, [c["path"] for c in consulted])
                if not audited:
                    self.assertEqual(cases, {})
                    self.assertEqual(report["skipped"], {"unsupported-statement": 2})
                    continue
                (case,) = cases.values()
                self.assertEqual(case["title"], "Quiet Fen - 07")  # control and astral characters dropped
                self.assertEqual(case["structure"], {"title": "Quiet Fen", "absolute_numbers": [7]})
                self.assertEqual(report["skipped"], {"unsupported-statement": 1})

    def test_replace_unicode_model(self):
        self.assertEqual(ax.xml_cleaner_replace_unicode("a\tb\nc\rd\x00\x1f e\ufffe\uffff\U0001F600\ue000"),
                         "a\tb\nc\rd e\ue000")

    def test_property_path_locals_on_context_parses(self):
        cases, report, _ = self.run_app("sonarr", {"P.cs": fixture("""
        [TestCase("Fern Gully 2011 S01E01", "Fern Gully", 2011)]
        public void title_info(string postTitle, string titleWithoutYear, int year)
        {
            var info = Parser.Parser.ParseTitle(postTitle).SeriesTitleInfo;
            info.TitleWithoutYear.Should().Be(titleWithoutYear);
            info.Year.Should().Be(year);
        }

        [TestCase("Fern Gully S01E02", 0)]
        public void no_year(string postTitle, int year)
        {
            var info = Parser.Parser.ParseTitle(postTitle).SeriesTitleInfo;
            info.Year.Should().Be(year);
        }

        [TestCase("Fern Gully S01E03")]
        public void call_tail(string postTitle)
        {
            var info = Parser.Parser.ParseTitle(postTitle).SeriesTitleInfo.Clean();
            info.Should().Be("x");
        }

        [TestCase("Fern.Gully.S01E04.AZERBAIJANI")]
        public void azerbaijani(string postTitle)
        {
            LanguageParser.ParseLanguages(postTitle).Should().BeEquivalentTo(new[] { Language.Azerbaijani });
        }
        """)})
        by_title = {c["title"]: c for c in cases.values()}
        self.assertEqual(by_title["Fern Gully 2011 S01E01"]["structure"], {"year": 2011})
        self.assertEqual(by_title["Fern Gully S01E02"]["structure"], {"year": None})
        self.assertEqual(by_title["Fern.Gully.S01E04.AZERBAIJANI"]["attributes"], {"language": ["az"]})
        self.assertEqual(report["skipped"], {"unsupported-local": 1})
        self.assertEqual(report["unprojected"]["no-corpus-axis:episode.SeriesTitleInfo.TitleWithoutYear"], 1)
        self.assertEqual(report["normalized"]["year-0-to-null"], 1)

    def test_skipped_rows_are_listed_by_id(self):
        _, report, _ = self.run_app("radarr", {"S.cs": fixture("""
        [TestCase("Slate Harbor 2001")]
        [TestCase("Slate Harbor 2002", Ignore = "upstream")]
        public void unsupported(string postTitle)
        {
            Parser.Parser.Slugify(postTitle).Should().Be("slate-harbor");
        }
        """)})
        self.assertEqual([(e["method"], e["reason"]) for e in report["skipped_ids"]],
                         [("unsupported", "unsupported-subject"), ("unsupported", "ignored-row")])
        self.assertTrue(all(e["id"].startswith("radarr-s-l") for e in report["skipped_ids"]))

    def test_unsupported_statement_invalidates_whole_row(self):
        cases, report, _ = self.run_app("sonarr", {"U.cs": fixture("""
        [TestCase("Quiet Fen 07", "Quiet Fen")]
        public void rewritten_input(string postTitle, string title)
        {
            postTitle = Cleaner.Rewrite(postTitle);
            var result = Parser.Parser.ParseTitle(postTitle);
            result.SeriesTitle.Should().Be(title);
        }

        [TestCase("Quiet.Fen.2004.WEB-DL")]
        public void property_tail_local(string title)
        {
            var result = QualityParser.ParseQuality(title).Wrapper;
            result.Quality.Source.Should().Be(QualitySource.WEBDL);
        }

        [TestCase("Quiet Fen 08", "Quiet Fen")]
        public void transformed_subject(string postTitle, string title)
        {
            var result = Parser.Parser.ParseSeriesName(postTitle).Clean();
            result.Should().Be(title);
        }
        """)})
        self.assertEqual(cases, {})
        self.assertEqual(report["skipped"], {"unsupported-local": 1, "unsupported-statement": 1,
                                             "unsupported-subject": 1})

    def test_range_locals_project_exact_absolute_numbers(self):
        cases, report, _ = self.run_app("sonarr", {"R.cs": fixture("""
        [TestCase("[Grp] Moss Hollow - 07-09 [720p]", "Moss Hollow", 7, 9)]
        [TestCase("[Grp] Moss Hollow - 12-12 [720p]", "Moss Hollow", 12, 12)]
        [TestCase("[Grp] Moss Hollow - 09-07 [720p]", "Moss Hollow", 9, 7)]
        public void span(string postTitle, string title, int first, int last)
        {
            var expected = Enumerable.Range(first, last - first + 1).ToArray();
            var result = Parser.Parser.ParseTitle(postTitle);
            result.Should().NotBeNull();
            result.AbsoluteEpisodeNumbers.Should().BeEquivalentTo(expected);
            result.SeriesTitle.Should().Be(title);
        }

        [TestCase("[Grp] Moss Hollow - 21-22 [720p]", 21, 2)]
        public void counted(string postTitle, int first, int count)
        {
            var expected = Enumerable.Range(first, count).ToArray();
            Parser.Parser.ParseTitle(postTitle).AbsoluteEpisodeNumbers.Should().BeEquivalentTo(expected);
        }

        [TestCase("[Grp] Moss Hollow - 31-33 [720p]", 31, 33)]
        public void other_offset(string postTitle, int first, int last)
        {
            var expected = Enumerable.Range(first, last - first).ToArray();
            Parser.Parser.ParseTitle(postTitle).AbsoluteEpisodeNumbers.Should().BeEquivalentTo(expected);
        }

        [TestCase("[Grp] Moss Hollow - 41-43 [720p]", "41", 43)]
        public void text_bound(string postTitle, string first, int last)
        {
            var expected = Enumerable.Range(first, last - first + 1).ToArray();
            Parser.Parser.ParseTitle(postTitle).AbsoluteEpisodeNumbers.Should().BeEquivalentTo(expected);
        }
        """)})
        by_title = {c["title"]: c for c in cases.values()}
        self.assertEqual(by_title["[Grp] Moss Hollow - 07-09 [720p]"]["structure"],
                         {"absolute_numbers": [7, 8, 9], "title": "Moss Hollow"})
        self.assertEqual(by_title["[Grp] Moss Hollow - 12-12 [720p]"]["structure"]["absolute_numbers"], [12])
        self.assertEqual(by_title["[Grp] Moss Hollow - 21-22 [720p]"]["structure"], {"absolute_numbers": [21, 22]})
        # A negative count throws in .NET; any other count shape or a non-integer bound is not modelled.
        self.assertEqual(len(cases), 3)
        self.assertEqual(report["skipped"], {"unsupported-local": 2, "unsupported-subject": 1})

    def test_array_literals_only_in_exact_list_assertions(self):
        cases, report, _ = self.run_app("sonarr", {"L.cs": fixture("""
        [TestCase("Moss.Hollow.S01E01.VOSTFR.GERMAN")]
        public void exact_languages(string postTitle)
        {
            var result = LanguageParser.ParseLanguages(postTitle);
            result.Should().BeEquivalentTo(new[] { Language.French, Language.German });
        }

        [TestCase("Moss.Hollow.S01E02.FLEMISH")]
        public void unmapped_language(string postTitle)
        {
            var result = LanguageParser.ParseLanguages(postTitle);
            result.Should().BeEquivalentTo(new[] { Language.Flemish, Language.English });
        }

        [TestCase("Moss Hollow - 14 [720p]", 14)]
        public void exact_numbers(string postTitle, int absolute)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            result.AbsoluteEpisodeNumbers.Should().BeEquivalentTo(new[] { absolute });
            result.Extras.Should().BeEmpty();
        }

        [TestCase("Moss Hollow - 15 [720p]", 15)]
        public void cast_element(string postTitle, double special)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            result.SpecialNumbers.Should().BeEquivalentTo(new[] { (decimal)special });
        }

        [TestCase("Moss Hollow - 16 [720p]", 16)]
        public void cast_element_on_an_axis(string postTitle, double absolute)
        {
            var result = Parser.Parser.ParseTitle(postTitle);
            result.AbsoluteEpisodeNumbers.Should().BeEquivalentTo(new[] { (decimal)absolute });
        }

        [TestCase("Moss.Hollow.S01E03.FRENCH")]
        public void contain_array(string postTitle)
        {
            LanguageParser.ParseLanguages(postTitle).Should().Contain(new[] { Language.French });
        }

        [TestCase("Moss.Hollow.S01E04.FRENCH")]
        public void array_local(string postTitle)
        {
            var expected = new[] { Language.French };
            LanguageParser.ParseLanguages(postTitle).Should().BeEquivalentTo(expected);
        }

        [TestCase("Moss.Hollow.S01E05.FRENCH")]
        public void array_block(string postTitle)
        {
            foreach (var language in new[] { Language.French }) { LanguageParser.ParseLanguages(postTitle).Should().Contain(language); }
        }
        """)})
        by_title = {c["title"]: c for c in cases.values()}
        self.assertEqual(by_title["Moss.Hollow.S01E01.VOSTFR.GERMAN"]["attributes"], {"language": ["de", "fr"]})
        self.assertEqual(by_title["Moss Hollow - 14 [720p]"]["structure"], {"absolute_numbers": [14]})
        self.assertEqual(len(cases), 2)
        # A cast is unreadable: harmless on a property with no corpus axis, fatal on an axis.
        self.assertEqual(report["skipped"], {"block-statement": 1, "no-projectable-assertion": 2,
                                             "unsupported-argument": 2, "unsupported-subject": 1})
        self.assertEqual(report["unprojected"]["no-corpus-axis:episode.SpecialNumbers"], 1)
        self.assertEqual(report["unprojected"]["language-without-iso639-1:Flemish"], 1)
        self.assertEqual(report["unprojected"]["no-corpus-axis:episode.Extras"], 1)

    def test_radarr_ordered_title_loops_project_title_and_alternates(self):
        loop = """
            var parsed = Parser.Parser.ParseMovieTitle(postTitle, true);
            parsed.MovieTitles.Count.Should().Be(titles.Length);
            for (var i = 0; i < parsed.MovieTitles.Count; i += STEP)
            {
                parsed.MovieTitles[i].Should().Be(titles[i]);
            }
        """
        cases, report, _ = self.run_app("radarr", {"T.cs": fixture("""
        [TestCase("Moss.Hollow.AKA.Fen.Light.1999.720p", new[] { "Moss Hollow AKA Fen Light", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.1999.720p", new[] { "Moss Hollow" })]
        [TestCase("Fen.AKA.Fen.1999.720p", new[] { "Fen AKA Fen", "Fen", "Fen" })]
        [TestCase("Fen.Light.1999.720p", new string[] { })]
        public void ordered(string postTitle, string[] titles)
        {""" + loop.replace("STEP", "1") + """
        }

        [TestCase("Moss.Hollow.AKA.Fen.Light.2001.720p", new[] { "Moss Hollow AKA Fen Light", "Moss Hollow", "Fen Light" })]
        public void stepped(string postTitle, string[] titles)
        {""" + loop.replace("STEP", "2") + """
        }

        [TestCase("Moss.Hollow.AKA.Fen.Light.2002.720p", new[] { "Moss Hollow AKA Fen Light", "Moss Hollow", "Fen Light" })]
        public void uncounted(string postTitle, string[] titles)
        {
            var parsed = Parser.Parser.ParseMovieTitle(postTitle, true);
            for (var i = 0; i < parsed.MovieTitles.Count; i += 1)
            {
                parsed.MovieTitles[i].Should().Be(titles[i]);
            }
        }
        """)})
        by_title = {c["title"]: c for c in cases.values()}
        self.assertEqual(by_title["Moss.Hollow.AKA.Fen.Light.1999.720p"]["structure"],
                         {"alternate_titles": ["Fen Light"], "title": "Moss Hollow"})
        self.assertEqual(by_title["Moss.Hollow.AKA.Fen.Light.1999.720p"]["hints"],
                         {"search_kind": "movie", "entry": "folder"})
        self.assertEqual(by_title["Moss.Hollow.1999.720p"]["structure"], {"alternate_titles": [], "title": "Moss Hollow"})
        self.assertEqual(len(cases), 2)
        self.assertEqual(report["skipped"], {"block-statement": 2, "no-projectable-assertion": 2})
        self.assertEqual(report["unprojected"], {"ambiguous-movie-titles": 1, "no-corpus-axis:movie.MovieTitles": 1})

    def test_range_locals_are_bounded_before_allocation(self):
        cases, report, _ = self.run_app("sonarr", {"B.cs": fixture("""
        [TestCase("[Grp] Moss Hollow - 01-02 [720p]", 1, 2000000000)]
        [TestCase("[Grp] Moss Hollow - 03-04 [720p]", 2147483647, 2)]
        [TestCase("[Grp] Moss Hollow - 05-06 [720p]", 1, 1001)]
        [TestCase("[Grp] Moss Hollow - 07-08 [720p]", 7, 1000)]
        [TestCase("[Grp] Moss Hollow - 09-10 [720p]", 2147483648, 1)]
        [TestCase("[Grp] Moss Hollow - 10-11 [720p]", -2147483649, 1)]
        public void counted(string postTitle, int first, int count)
        {
            var expected = Enumerable.Range(first, count).ToArray();
            Parser.Parser.ParseTitle(postTitle).AbsoluteEpisodeNumbers.Should().BeEquivalentTo(expected);
        }

        [TestCase("[Grp] Moss Hollow - 11-12 [720p]", -2147483648, 2147483647)]
        [TestCase("[Grp] Moss Hollow - 12-13 [720p]", 0, 2147483647)]
        [TestCase("[Grp] Moss Hollow - 13-14 [720p]", 2147483600, 2147483647)]
        public void spanned(string postTitle, int first, int last)
        {
            var expected = Enumerable.Range(first, last - first + 1).ToArray();
            Parser.Parser.ParseTitle(postTitle).AbsoluteEpisodeNumbers.Should().BeEquivalentTo(expected);
        }
        """)})
        by_title = {c["title"]: c for c in cases.values()}
        self.assertEqual(len(by_title["[Grp] Moss Hollow - 07-08 [720p]"]["structure"]["absolute_numbers"]), 1000)
        # Ends at int.MaxValue exactly: .NET allows it.
        self.assertEqual(by_title["[Grp] Moss Hollow - 13-14 [720p]"]["structure"]["absolute_numbers"][-1], 2147483647)
        self.assertEqual(len(cases), 2)
        self.assertEqual(report["skipped"], {"range-out-of-bounds": 7})

    def test_radarr_title_loops_require_the_name_to_decompose_into_its_parts(self):
        loop = """
            var parsed = Parser.Parser.ParseMovieTitle(postTitle, true);
            parsed.MovieTitles.Count.Should().Be(titles.Length);
            for (var i = 0; i < parsed.MovieTitles.Count; i += 1)
            {
                parsed.MovieTitles[i].Should().Be(titles[i]);
            }
        """
        cases, report, _ = self.run_app("radarr", {"D.cs": fixture("""
        [TestCase("Moss.Hollow.aka.Fen.Light.1999", new[] { "Moss Hollow aka Fen Light", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.(aka.Fen.Light).2000", new[] { "Moss Hollow (aka Fen Light)", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.Fen.Light.2001", new[] { "Moss Hollow / Fen Light", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.Fen.Light.2002", new[] { "Copper Bay AKA Fen Light", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.Fen.Light.2003", new[] { "Moss Hollow AKA Fen Light AKA Tern", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.Fen.Light.2004", new[] { "Moss Hollow Fen Light", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.Fen.Light.2005", new[] { "Fen Light AKA Moss Hollow", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.Fen.Light.2006", new[] { "Moss Hollow AKA Fen Light)", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.Fen.Light.2007", new[] { "Moss Hollow (/ Fen Light)", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.Fen.Light.2008", new[] { "Moss Hollow (aka Fen Light", "Moss Hollow", "Fen Light" })]
        [TestCase("Moss.Hollow.Fen.Light.2009", new[] { "Moss Hollow (aka Fen Light / Tern)", "Moss Hollow", "Fen Light", "Tern" })]
        [TestCase("Moss.Hollow.Fen.Light.2010", new[] { "Moss Hollow / Fen Light (aka Tern)", "Moss Hollow", "Fen Light", "Tern" })]
        public void ordered(string postTitle, string[] titles)
        {""" + loop + """
        }
        """)})
        by_title = {c["title"]: c for c in cases.values()}
        for title in ("Moss.Hollow.aka.Fen.Light.1999", "Moss.Hollow.(aka.Fen.Light).2000", "Moss.Hollow.Fen.Light.2001"):
            self.assertEqual(by_title[title]["structure"], {"alternate_titles": ["Fen Light"], "title": "Moss Hollow"})
        self.assertEqual(by_title["Moss.Hollow.Fen.Light.2010"]["structure"],
                         {"alternate_titles": ["Fen Light", "Tern"], "title": "Moss Hollow"})
        self.assertEqual(len(cases), 4)
        self.assertEqual(report["skipped"], {"no-projectable-assertion": 8})
        self.assertEqual(report["unprojected"], {"undecomposed-movie-titles": 8})

    def test_conflicting_assertions_poison_axis_permanently(self):
        cases, report, _ = self.run_app("sonarr", {"C.cs": fixture("""
        [TestCase("Moth.Hollow.S03E01-GRP", "GRP", "OTHER")]
        public void conflict(string title, string a, string b)
        {
            var result = Parser.Parser.ParseTitle(title);
            result.ReleaseGroup.Should().Be(a);
            result.ReleaseGroup.Should().Be(b);
            result.ReleaseGroup.Should().Be(a);
            result.FullSeason.Should().BeFalse();
        }
        """)})
        (case,) = cases.values()
        self.assertNotIn("attributes", case)
        self.assertEqual(report["unprojected"]["conflicting-assertions:group"], 3)

    def test_list_constraints_must_all_agree(self):
        cases, report, _ = self.run_app("sonarr", {"K.cs": fixture("""
        [TestCase("Ash.Creek.S01E01E02", new[] { 1, 2 }, 3)]
        public void exact_vs_count(string title, int[] episodes, int count)
        {
            var result = Parser.Parser.ParseTitle(title);
            result.EpisodeNumbers.Should().BeEquivalentTo(episodes);
            result.EpisodeNumbers.Should().HaveCount(count);
            result.FullSeason.Should().BeFalse();
        }

        [TestCase("Ash.Creek.S01E03E04", new[] { 3, 4 }, new[] { 4, 5 })]
        public void repeated_exact_sets(string title, int[] a, int[] b)
        {
            var result = Parser.Parser.ParseTitle(title);
            result.EpisodeNumbers.Should().BeEquivalentTo(a);
            result.EpisodeNumbers.Should().BeEquivalentTo(b);
            result.FullSeason.Should().BeFalse();
        }

        [TestCase("Ash.Creek.S01E06", 6, 7)]
        public void first_vs_single(string title, int a, int b)
        {
            var result = Parser.Parser.ParseTitle(title);
            result.EpisodeNumbers.Should().HaveCount(1);
            result.EpisodeNumbers.First().Should().Be(a);
            result.EpisodeNumbers.Single().Should().Be(b);
            result.FullSeason.Should().BeFalse();
        }

        [TestCase("Ash.Creek.S01E08E09", new[] { 9, 8 }, new[] { 8, 9 })]
        public void agreeing_repeats(string title, int[] episodes, int[] same)
        {
            var result = Parser.Parser.ParseTitle(title);
            result.EpisodeNumbers.Should().BeEquivalentTo(episodes);
            result.EpisodeNumbers.Should().BeEquivalentTo(same);
            result.EpisodeNumbers.Should().HaveCount(2);
        }
        """)})
        by_title = {c["title"]: c["structure"] for c in cases.values()}
        for title in ("Ash.Creek.S01E01E02", "Ash.Creek.S01E03E04", "Ash.Creek.S01E06"):
            self.assertEqual(by_title[title], {"full_season": False})
        self.assertEqual(by_title["Ash.Creek.S01E08E09"], {"episodes": [8, 9]})
        self.assertEqual(report["unprojected"]["conflicting-assertions:episodes"], 2 + 2 + 3)

    def test_failed_sonarr_quality_poisons_expanded_axes(self):
        facts = [("T", "quality", "@sonarr-quality", None, "Be", ("Quality", "NoSuchQuality")),
                 ("T", "quality", "@sonarr-quality", None, "Be", ("Quality", "WEBDL720p"))]
        ref = {"qualities": {"WEBDL720p": ("Web", 720)}}
        structure, attributes, unprojected, _ = ax.project("sonarr", "tv", facts, ref)
        self.assertEqual((structure, attributes), ({}, {}))
        self.assertEqual(unprojected["unknown-enum:quality"], 1)
        self.assertEqual(sum(v for k, v in unprojected.items() if k.startswith("axis-poisoned:")), 3)

    REVISION_FIXTURE = fixture("""
        [TestCase("Lantern.Harbor.2024.PROPER.720p", 2)]
        public void version_only(string title, int version)
        {
            QualityParser.ParseQuality(title).Revision.Version.Should().Be(version);
        }

        [TestCase("Lantern.Harbor.2024.REAL.720p", 1)]
        public void real_only(string title, int real)
        {
            QualityParser.ParseQuality(title).Revision.Real.Should().Be(real);
        }

        [TestCase("Lantern.Harbor.2024.REPACK.720p", true, 2)]
        [TestCase("Lantern.Harbor.2024.PROPER.1080p", false, 2)]
        public void repack(string title, bool isRepack, int version)
        {
            var result = QualityParser.ParseQuality(title);
            result.Revision.Version.Should().Be(version);
            result.Revision.IsRepack.Should().Be(isRepack);
        }

        [TestCase("Lantern.Harbor.2024.RERIP.720p")]
        public void repack_flag(string title)
        {
            QualityParser.ParseQuality(title).Revision.IsRepack.Should().BeTrue();
        }

        [TestCase("Lantern.Harbor.2024.REPACK2.720p", 3, 2)]
        public void conflicting(string title, int first, int second)
        {
            var result = QualityParser.ParseQuality(title);
            result.Revision.Version.Should().Be(first);
            result.Revision.Version.Should().Be(second);
        }

        [TestCase("Lantern.Harbor.2024.720p", 0, false)]
        [TestCase("Lantern.Harbor.2024.REPACK.720p", 1, true)]
        public void invalid(string title, int version, bool isRepack)
        {
            var result = QualityParser.ParseQuality(title);
            result.Revision.Version.Should().Be(version);
            result.Revision.IsRepack.Should().Be(isRepack);
        }
        """)

    def test_partial_revision_asserts_only_named_fields(self):
        for app in ("radarr", "sonarr"):
            with self.subTest(app=app):  # each app builds its own fixture repository
                cases, report, _ = self.run_app(app, {"R.cs": self.REVISION_FIXTURE})
                got = {c["title"]: c["attributes"]["revision"] for c in cases.values()}
                self.assertEqual(got, {
                    "Lantern.Harbor.2024.PROPER.720p": {"version": 2},  # real and is_repack are never filled in
                    "Lantern.Harbor.2024.REAL.720p": {"real": 1},
                    "Lantern.Harbor.2024.REPACK.720p": {"is_repack": True, "version": 2},
                    "Lantern.Harbor.2024.PROPER.1080p": {"is_repack": False, "version": 2},
                    "Lantern.Harbor.2024.RERIP.720p": {"is_repack": True},
                })
                self.assertNotIn("partial-revision", report["unprojected"])
                self.assertEqual(report["unprojected"]["conflicting-assertions:revision"], 2)
                self.assertEqual(report["unprojected"]["type-mismatch:revision.version"], 1)  # version 0
                self.assertEqual(report["unprojected"]["axis-poisoned:revision"], 1)
                self.assertEqual(report["unprojected"]["invalid-for-schema:revision"], 2)  # repack at version 1
                self.assertEqual(report["skipped"], {"no-projectable-assertion": 3})

    def test_revision_apps_gate_projection(self):
        ax.REVISION_APPS.discard("sonarr")
        self.addCleanup(ax.REVISION_APPS.add, "sonarr")
        cases, report, _ = self.run_app("sonarr", {"R.cs": self.REVISION_FIXTURE})
        self.assertEqual(cases, {})
        self.assertEqual(report["unprojected"]["partial-revision"], 13)
        self.assertEqual(report["skipped"], {"no-projectable-assertion": 8})

    def test_fingerprinted_sonarr_helper_projects_version(self):
        tests = {"Q.cs": fixture("""
        [TestCase("Reed.Lake.S01E01.720p.WEB-DL", false)]
        [TestCase("Reed.Lake.S01E02.PROPER.720p.WEB-DL", true)]
        public void webdl(string title, bool proper)
        {
            ParseAndVerifyQuality(title, Quality.WEBDL720p, proper);
        }

        private void ParseAndVerifyQuality(string title, Quality expected, bool proper)
        {
            var parsed = QualityParser.ParseQuality(title);
            parsed.Quality.Should().Be(expected);
            parsed.Revision.Version.Should().Be(proper ? 2 : 1);
        }
        """)}
        cases, report, _ = self.run_app("sonarr", tests)
        self.assertEqual(cases, {})  # fingerprint differs from the pinned helper
        self.assertEqual(report["skipped"], {"helper-call-not-expanded": 2})

        ax.HELPER_FINGERPRINTS["sonarr"] = ax.helper_fingerprint(ax.lex(tests["Q.cs"]))
        self.tmp.cleanup()
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        cases, _, _ = self.run_app("sonarr", tests)
        got = {c["title"]: c["attributes"] for c in cases.values()}
        quality = {"modifier": "none", "resolution": 720, "source": "webdl"}
        self.assertEqual(got, {
            "Reed.Lake.S01E01.720p.WEB-DL": {**quality, "revision": {"version": 1}},
            "Reed.Lake.S01E02.PROPER.720p.WEB-DL": {**quality, "revision": {"version": 2}},
        })

    def test_row_accounting_ignores_and_generators(self):
        _, report, _ = self.run_app("radarr", {"G.cs": fixture("""
        public static object[] Rows = { new object[] { "Fern.Gully.2001", 2001 } };

        [TestCase("Fern.Gully.2001-GRP", "GRP")]
        [TestCase("Fern.Gully.2002-GRP", "GRP", Ignore = "flaky")]
        // [TestCase("commented", "x")]
        public void group(string title, string expected)
        {
            ReleaseGroupParser.ParseReleaseGroup(title).Should().Be(expected);
        }

        [Test]
        [TestCaseSource(nameof(Rows))]
        public void generated(string title, int year)
        {
            Parser.Parser.ParseMovieTitle(title).Year.Should().Be(year);
        }
        """)})
        self.assertEqual((report["discovered_rows"], report["emitted_rows"]), (2, 1))
        self.assertEqual(report["skipped"], {"ignored-row": 1})
        self.assertEqual((report["generator_declarations"], report["commented_rows"]), (1, 1))
        # The generator row is expanded and counted apart from the inline rows.
        self.assertEqual((report["generator_rows"], report["generator_emitted_rows"], report["generator_cases"]),
                         (1, 1, 1))

    SONARR_HELPER = """
        private void ParseAndVerifyQuality(string title, Quality expected, bool proper)
        {
            var parsed = QualityParser.ParseQuality(title);
            parsed.Quality.Should().Be(expected);
            parsed.Revision.Version.Should().Be(proper ? 2 : 1);
        }
"""

    def test_generators_expand_names_loops_and_paths(self):
        tests = {"G.cs": fixture("""
        public static object[] Own =
        {
            new object[] { Quality.WEBDL720p },
            new object[] { Quality.Bluray1080pRemux },
        };

        public static object[] Other =
        {
            new object[] { "720p WEB DL", Quality.WEBDL720p },
            new object[] { "Remux 1080p", Quality.Bluray1080pRemux },
        };

        public static object[] Paths =
        {
            new object[] { @"C:\\Dir\\Moss.Creek.S01E01.720p.WEB-DL-GRP\\0a1b2c.mkv".AsOsAgnostic(), "Moss Creek" },
            { @"C:\\Dir\\other.mkv".AsOsAgnostic(), "Other" },
        };

        [Test]
        [TestCaseSource(nameof(Own))]
        public void own_name(Quality quality)
        {
            var fileName = string.Format("Moss Creek S01E01 [{0}]", quality.Name);
            var result = QualityParser.ParseQuality(fileName);
            result.Quality.Should().Be(quality);
        }

        [Test]
        [TestCaseSource("Other")]
        public void other(string qualityString, Quality quality)
        {
            foreach (var c in new char[] { '-', '_' })
            {
                var title = string.Format("Moss Creek S01E01 {0}", qualityString.Replace(' ', c));

                ParseAndVerifyQuality(title, quality, false);
            }
        }

        [Test]
        [TestCaseSource(nameof(Paths))]
        public void hashed(string path, string title)
        {
            var result = Parser.Parser.ParsePath(path);
            result.SeriesTitle.Should().Be(title);
        }

        [Test]
        [TestCaseSource(nameof(Missing))]
        public void missing(string title)
        {
            Parser.Parser.ParseTitle(title).SeriesTitle.Should().Be("x");
        }
        """ + self.SONARR_HELPER)}
        ax.HELPER_FINGERPRINTS["sonarr"] = ax.helper_fingerprint(ax.lex(tests["G.cs"]))
        cases, report, _ = self.run_app("sonarr", tests)
        webdl = {"modifier": "none", "resolution": 720, "source": "webdl"}
        remux = {"modifier": "remux", "resolution": 1080, "source": "bluray"}
        got = {c["id"].removeprefix("sonarr-g-"): (c["title"], c.get("attributes"), c["hints"]) for c in cases.values()}
        path_case = got.pop("l20")
        self.assertEqual(path_case, ("C:\\Dir\\Moss.Creek.S01E01.720p.WEB-DL-GRP\\0a1b2c.mkv", None,
                                     {"search_kind": "tv", "entry": "path"}))
        self.assertEqual(cases["sonarr-g-l20"]["structure"], {"title": "Moss Creek"})
        self.assertEqual(got, {
            "l8": ("Moss Creek S01E01 [WEBDL-720p]", webdl, {}),
            "l9": ("Moss Creek S01E01 [Bluray-1080p Remux]", remux, {}),
            "l14-i1": ("Moss Creek S01E01 720p-WEB-DL", {**webdl, "revision": {"version": 1}}, {}),
            "l14-i2": ("Moss Creek S01E01 720p_WEB_DL", {**webdl, "revision": {"version": 1}}, {}),
            "l15-i1": ("Moss Creek S01E01 Remux-1080p", {**remux, "revision": {"version": 1}}, {}),
            "l15-i2": ("Moss Creek S01E01 Remux_1080p", {**remux, "revision": {"version": 1}}, {}),
        })
        self.assertTrue(cases["sonarr-g-l14-i2"]["source_ref"].endswith("G.cs:14 other #2"))
        self.assertEqual((report["discovered_rows"], report["emitted_rows"], report["skipped"]), (0, 0, {}))
        self.assertEqual(report["generator_declarations"], 4)
        self.assertEqual((report["generator_rows"], report["generator_emitted_rows"], report["generator_cases"]),
                         (6, 5, 7))
        self.assertEqual(report["generator_skipped"], {"unparsed-generator-row": 1, "unresolved-generator-source": 1})

    def test_path_entries_project_with_the_path_hint(self):
        cases, report, _ = self.run_app("sonarr", {"P.cs": fixture("""
        [TestCase(@"D:\\Shows\\Moss Creek\\Season 2\\04 Low Water.mkv", 2, 4)]
        [TestCase("/shows/Moss Creek/Season 3/05.mkv", 3, 5)]
        public void from_path(string path, int season, int episode)
        {
            var result = Parser.Parser.ParsePath(path.AsOsAgnostic());
            result.EpisodeNumbers.Should().HaveCount(1);
            result.SeasonNumber.Should().Be(season);
            result.EpisodeNumbers[0].Should().Be(episode);
            ExceptionVerification.IgnoreWarns();
        }

        [TestCase(@"D:\\Shows\\Moss.Creek.S01E01.mkv")]
        public void raw_path(string path)
        {
            Parser.Parser.ParsePath(path).SeasonNumber.Should().Be(1);
        }

        [TestCase("Moss.Creek.S01E02.mkv")]
        public void second_index(string title)
        {
            Parser.Parser.ParseTitle(title).EpisodeNumbers[1].Should().Be(2);
        }

        [TestCase("Moss.Creek.S01E02.mkv")]
        public void path_and_title(string title)
        {
            Parser.Parser.ParsePath(title.AsOsAgnostic()).SeasonNumber.Should().Be(1);
            Parser.Parser.ParseTitle(title).SeasonNumber.Should().Be(1);
        }

        [TestCase("Moss.Creek.S01E02.720p.WEB-DL.mkv", Quality.WEBDL720p)]
        public void inline_whole_quality(string title, Quality quality)
        {
            var result = Parser.Parser.ParseTitle(title);
            result.SeasonNumber.Should().Be(1);
            result.Quality.Quality.Should().Be(quality);
        }

        [TestCase(@"D:\\Films\\Pine.Hollow.2001.mkv")]
        public void other_app_entry(string path)
        {
            Parser.Parser.ParseMoviePath(path.AsOsAgnostic()).Year.Should().Be(2001);
        }
        """)})
        structure = {c["id"].removeprefix("sonarr-p-"): (c["title"], c["hints"], c["structure"]) for c in cases.values()}
        path = {"search_kind": "tv", "entry": "path"}
        self.assertEqual(structure, {
            "l6": ("D:\\Shows\\Moss Creek\\Season 2\\04 Low Water.mkv", path, {"episodes": [4], "seasons": [2]}),
            "l7": ("/shows/Moss Creek/Season 3/05.mkv", path, {"episodes": [5], "seasons": [3]}),
            "l36": ("Moss.Creek.S01E02.720p.WEB-DL.mkv", {"search_kind": "tv"}, {"seasons": [1]}),
        })
        self.assertNotIn("attributes", cases["sonarr-p-l36"])  # whole quality stays generator-only inline
        self.assertEqual(report["skipped"], {"path-not-os-agnostic": 1, "unsupported-accessor": 1,
                                             "mixed-entries": 1, "unsupported-subject": 1})
        self.assertEqual(report["unprojected"], {"no-corpus-axis:episode.Quality.Quality": 1})

    def test_radarr_path_generator_projects_whole_quality(self):
        cases, report, consulted = self.run_app("radarr", {"H.cs": fixture("""
        public static object[] Hashed =
        {
            new object[] { @"C:\\Films\\Pine.Hollow.2001.720p.WEB-DL-GRP\\0a1b2c.mkv".AsOsAgnostic(), "Pine Hollow", Quality.WEBDL720p, "GRP" },
            new object[] { @"C:\\Films\\Pine.Hollow.2001.DVDRip\\0a1b2c.mkv".AsOsAgnostic(), "Pine Hollow", Quality.DVD, null },
            new object[] { @"C:\\Films\\Pine.Hollow.2001.Remux\\0a1b2c.mkv".AsOsAgnostic(), "Pine Hollow", Quality.Remux1080p, null },
            new object[] { @"C:\\Films\\Pine.Hollow\\0a1b2c.mkv".AsOsAgnostic(), "Pine Hollow", Quality.Unknown, null },
            new object[] { @"C:\\Films\\Pine.Hollow\\0a1b2c.mkv".AsOsAgnostic(), "Pine Hollow", Quality.NoSuch, null },
        };

        [Test]
        [TestCaseSource(nameof(Hashed))]
        public void hashed(string path, string title, Quality quality, string releaseGroup)
        {
            var result = Parser.Parser.ParseMoviePath(path);
            result.PrimaryMovieTitle.Should().Be(title);
            result.Quality.Quality.Should().Be(quality);
            result.ReleaseGroup.Should().Be(releaseGroup);
        }
        """)})
        got = {c["id"].removeprefix("radarr-h-"): (c["hints"], c["structure"], c["attributes"]) for c in cases.values()}
        hints = {"search_kind": "movie", "entry": "path"}
        title = {"title": "Pine Hollow"}
        self.assertEqual(got, {
            "l8": (hints, title, {"group": "GRP", "modifier": "none", "resolution": 720, "source": "webdl"}),
            "l9": (hints, title, {"group": None, "modifier": "none", "resolution": None, "source": "dvd"}),
            "l10": (hints, title, {"group": None, "modifier": "remux", "resolution": 1080, "source": "bluray"}),
            # Unknown asserts no source or resolution and makes no modifier assertion.
            "l11": (hints, title, {"group": None, "resolution": None, "source": None}),
            # An unknown member poisons every axis the whole quality expands into.
            "l12": (hints, title, {"group": None}),
        })
        self.assertEqual(report["generator_skipped"], {})
        self.assertEqual(+report["unprojected"], {"unknown-enum:quality": 1})
        self.assertIn("src/NzbDrone.Core/Qualities/Quality.cs", [c["path"] for c in consulted])

    def test_generator_rows_are_all_or_nothing_and_shapes_stay_generator_only(self):
        cases, report, _ = self.run_app("radarr", {"G.cs": fixture("""
        public static object[] Rows =
        {
            new object[] { "Pine Hollow 2001", 2001 },
            new object[] { "Pine Hollow", "none" },
        };

        [Test]
        [TestCaseSource(nameof(Rows))]
        public void each(string text, int year)
        {
            foreach (var c in new char[] { '.', ' ' })
            {
                var title = string.Format("{0} 720p", text.Replace(' ', c));
                Parser.Parser.ParseMovieTitle(title).Year.Should().Be(year);
            }
        }

        [TestCase("Pine Hollow 2001", 2001)]
        public void inline_format(string text, int year)
        {
            var title = string.Format("{0} 720p", text);
            Parser.Parser.ParseMovieTitle(title).Year.Should().Be(year);
        }

        [Test, Ignore("flaky")]
        [TestCaseSource(nameof(Rows))]
        public void ignored(string text, int year)
        {
            Parser.Parser.ParseMovieTitle(text).Year.Should().Be(year);
        }
        """)})
        self.assertEqual(sorted(c["title"] for c in cases.values()),
                         ["Pine Hollow 2001 720p", "Pine.Hollow.2001 720p"])
        self.assertEqual(cases["radarr-g-l8-i1"]["hints"], {"search_kind": "movie"})
        # The second row fails on both titles and is skipped once, as one row; the
        # inline string.Format local stays outside the inline allowlist.
        self.assertEqual((report["generator_rows"], report["generator_emitted_rows"], report["generator_cases"]),
                         (4, 1, 2))
        self.assertEqual(report["unprojected"], {"invalid-for-schema:year": 2})
        self.assertEqual(report["skipped"], {"unsupported-subject": 1})
        self.assertEqual(report["generator_skipped"], {"ignore-method": 2, "no-projectable-assertion": 1})

    def test_radarr_values_folder_mode_and_absence_normalization(self):
        cases, report, _ = self.run_app("radarr", {"M.cs": fixture("""
        [TestCase("Copper.Bay.1998.EXTENDED.720p", "Copper Bay", 1998, "EXTENDED")]
        [TestCase("Copper.Bay.720p", "Copper Bay", 0, "")]
        public void movie(string postTitle, string title, int year, string edition)
        {
            var parsed = Parser.Parser.ParseMovieTitle(postTitle);
            parsed.PrimaryMovieTitle.Should().Be(title);
            parsed.Year.Should().Be(year);
            parsed.Edition.Should().Be(edition);
        }

        [TestCase("Copper.Bay.1998.720p")]
        public void folder(string postTitle)
        {
            var parsed = Parser.Parser.ParseMovieTitle(postTitle, true);
            parsed.Year.Should().Be(1998);
        }

        [TestCase("Copper.Bay.1998.2160p")]
        public void direct_quality(string title)
        {
            var parsed = QualityParser.ParseQuality(title);
            parsed.Quality.Resolution.Should().Be((int)Resolution.R1080p);
            parsed.Quality.Source.Should().Be(QualitySource.WEBRIP);
        }
        """)})
        by_title = {c["title"]: c for c in cases.values()}
        self.assertEqual(by_title["Copper.Bay.1998.EXTENDED.720p"]["structure"],
                         {"editions": ["EXTENDED"], "title": "Copper Bay", "year": 1998})
        self.assertEqual(by_title["Copper.Bay.720p"]["structure"], {"editions": [], "title": "Copper Bay", "year": None})
        self.assertEqual(by_title["Copper.Bay.1998.2160p"]["attributes"], {"resolution": 1080, "source": "webrip"})
        self.assertEqual((by_title["Copper.Bay.1998.720p"]["structure"], by_title["Copper.Bay.1998.720p"]["hints"]),
                         ({"year": 1998}, {"search_kind": "movie", "entry": "folder"}))
        self.assertEqual(report["skipped"], {})
        self.assertEqual(report["normalized"], {"absent-edition-to-empty-list": 1, "year-0-to-null": 1})

    def test_fingerprinted_helper_only(self):
        tests = {"Q.cs": fixture("""
        [TestCase("Salt.Marsh.2010.720p.WEB-DL", false)]
        public void webdl(string title, bool proper)
        {
            ParseAndVerifyQuality(title, QualitySource.WEBDL, proper, Resolution.R720p);
        }

        [TestCase("Salt.Marsh.2010.PROPER.CAM", true)]
        public void cam(string title, bool proper)
        {
            ParseAndVerifyQuality(title, QualitySource.CAM, proper, Resolution.Unknown);
        }

        [TestCase("Salt.Marsh.2010.1080p.REMUX", false)]
        public void remux(string title, bool proper)
        {
            ParseAndVerifyQuality(title, QualitySource.BLURAY, proper, Resolution.R1080p, Modifier.REMUX);
        }
        """ + RADARR_HELPER)}
        cases, report, _ = self.run_app("radarr", tests)
        self.assertEqual(cases, {})  # fingerprint differs from the pinned helper
        self.assertEqual(report["skipped"], {"helper-call-not-expanded": 3})

        ax.HELPER_FINGERPRINTS["radarr"] = ax.helper_fingerprint(ax.lex(tests["Q.cs"]))
        self.tmp.cleanup()
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        cases, _, _ = self.run_app("radarr", tests)
        got = {c["title"]: c["attributes"] for c in cases.values()}
        self.assertEqual(got, {
            # NONE modifier unasserted; proper false asserts version 1 only
            "Salt.Marsh.2010.720p.WEB-DL": {"resolution": 720, "revision": {"version": 1}, "source": "webdl"},
            # Unknown resolution unasserted, not null
            "Salt.Marsh.2010.PROPER.CAM": {"revision": {"version": 2}, "source": "cam"},
            "Salt.Marsh.2010.1080p.REMUX": {"modifier": "remux", "resolution": 1080, "revision": {"version": 1},
                                            "source": "bluray"},
        })
        changed = {"Q.cs": tests["Q.cs"].replace("if (modifier != Modifier.NONE)", "if (true)")}
        self.assertNotEqual(ax.helper_fingerprint(ax.lex(changed["Q.cs"])), ax.HELPER_FINGERPRINTS["radarr"])

    def test_dirty_working_tree_is_ignored_and_provenance_is_strict(self):
        root = self.repo("sonarr", {"D.cs": fixture("""
        [TestCase("Reed.Lake.S01E01-GRP", "GRP")]
        public void group(string title, string expected)
        {
            ReleaseGroupParser.ParseReleaseGroup(title).Should().Be(expected);
        }
        """)})
        (root / TESTS / "D.cs").write_text(fixture("""
        [TestCase("Tampered.S01E01-BAD", "BAD")]
        public void group(string title, string expected)
        {
            ReleaseGroupParser.ParseReleaseGroup(title).Should().Be(expected);
        }
        """))
        (root / TESTS / "Untracked.cs").write_text("garbage")
        results = {"sonarr": ax.extract_app("sonarr", root)}
        (case,) = results["sonarr"][3]
        self.assertEqual(case["title"], "Reed.Lake.S01E01-GRP")
        self.assertEqual([r["path"] for r in results["sonarr"][2]], [TESTS + "D.cs"])
        (source,) = ax.provenance(results)["sources"]
        self.assertEqual(set(source), {"id", "origin", "license", "description", "repository", "revision",
                                       "path", "license_url"})
        self.assertEqual(source["revision"], ax.APPS["sonarr"]["revision"])
        self.assertNotIn("Reed.Lake", json.dumps(source))
        ax.APPS["sonarr"]["revision"] = "0" * 40
        with self.assertRaises(SystemExit):
            ax.extract_app("sonarr", root)


def report_line(test, needle):
    """Line number of the TestCase holding needle in the most recent synthetic file."""
    for path in Path(test.tmp.name).rglob("*.cs"):
        for number, line in enumerate(path.read_text().splitlines(), 1):
            if needle in line and "TestCase" in line:
                return number
    raise AssertionError(needle)


if __name__ == "__main__":
    unittest.main()
