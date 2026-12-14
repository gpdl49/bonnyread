"""Synthetic tests for arr_export.py.

Run from the repository root:
  python3 -I -B -m unittest discover -s internal/releaseparser/eval -p 'arr_export_test.py'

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

SPEC = importlib.util.spec_from_file_location("arr_export", Path(__file__).with_name("arr_export.py"))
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
}
RADARR_HELPER = """
        private void ParseAndVerifyQuality(string title, QualitySource source, bool proper, Resolution resolution, Modifier modifier = Modifier.NONE)
        {
            var result = QualityParser.ParseQuality(title);
            if (resolution != Resolution.Unknown) { result.Quality.Resolution.Should().Be((int)resolution); }
            result.Quality.Source.Should().Be(source);
            if (modifier != Modifier.NONE) { result.Quality.Modifier.Should().Be(modifier); }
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

    def repo(self, app, tests):
        root = Path(self.tmp.name) / app
        files = {**(SONARR_SUPPORT if app == "sonarr" else RADARR_SUPPORT),
                 **{TESTS + name: text for name, text in tests.items()}}
        for path, text in files.items():
            (root / path).parent.mkdir(parents=True, exist_ok=True)
            (root / path).write_text(text)
        git(root.parent, "init", "-q", str(root))
        git(root, "add", "-A")
        git(root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "fixture")
        ax.APPS[app]["revision"] = git(root, "rev-parse", "HEAD")
        return root

    def run_app(self, app, tests):
        evidence, consulted, reports, cases = ax.extract_app(app, self.repo(app, tests))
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

    def test_contains_only_language_is_skipped_but_counted_exact_set_is_emitted(self):
        cases, report, _ = self.run_app("sonarr", {"L.cs": fixture("""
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
        """)})
        self.assertEqual([c["attributes"] for c in cases.values()], [{"language": ["de"]}])
        self.assertEqual(report["skipped"]["no-projectable-assertion"], 1)
        self.assertEqual(report["unprojected"]["contains-only:language"], 1)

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

    def test_partial_revision_is_never_completed(self):
        cases, report, _ = self.run_app("radarr", {"R.cs": fixture("""
        [TestCase("Lantern.Harbor.2024.PROPER.720p", 2)]
        public void version_only(string title, int version)
        {
            QualityParser.ParseQuality(title).Revision.Version.Should().Be(version);
        }
        """)})
        self.assertEqual(cases, {})
        self.assertEqual(report["unprojected"]["partial-revision"], 1)
        self.assertEqual(report["skipped"]["no-projectable-assertion"], 1)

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
        self.assertEqual(report["skipped"], {"folder-mode-entry": 1})
        self.assertEqual(report["normalized"], {"absent-edition-to-empty-list": 1, "year-0-to-null": 1})

    def test_fingerprinted_helper_only(self):
        tests = {"Q.cs": fixture("""
        [TestCase("Salt.Marsh.2010.720p.WEB-DL", false)]
        public void webdl(string title, bool proper)
        {
            ParseAndVerifyQuality(title, QualitySource.WEBDL, proper, Resolution.R720p);
        }

        [TestCase("Salt.Marsh.2010.CAM", false)]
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
            "Salt.Marsh.2010.720p.WEB-DL": {"resolution": 720, "source": "webdl"},  # NONE modifier unasserted
            "Salt.Marsh.2010.CAM": {"source": "cam"},  # Unknown resolution unasserted, not null
            "Salt.Marsh.2010.1080p.REMUX": {"modifier": "remux", "resolution": 1080, "source": "bluray"},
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
