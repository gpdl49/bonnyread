#!/usr/bin/env python3
"""Project supported inline NUnit cases into local JSONL with source locations."""
import json
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PINS = {
    "sonarr": "a8a82905e7cebad06a8414d84124cd13899abb89",
    "radarr": "c90668a520664ad0c91812cfee57c41928ad2148",
}
DIRECTORY = "src/NzbDrone.Core.Test/ParserTests"
METHOD = re.compile(
    r"(?P<attrs>(?:^[ \t]*\[TestCase\([^\n]*\)\][ \t]*(?://[^\n]*)?\n|^[ \t]*(?://[^\n]*)?\n)+)"
    r"(?:^[ \t]*(?://[^\n]*)?\n)*[ \t]*public void (?P<name>\w+)\([^\n]*\)\n"
    r"[ \t]*\{(?P<body>.*?)^        \}", re.M | re.S,
)
# C# regular and verbatim strings, integers, booleans, enum names and int arrays.
VALUE = re.compile(r'@"(?:[^"]|"")*"|"(?:[^"\\]|\\.)*"|new(?: int)?\[\]\s*\{[^}]*\}|[\w.]+')

def arguments(remainder):
    values = []
    while remainder:
        match = VALUE.match(remainder)
        if not match:
            raise ValueError()
        token = match[0]
        if token.startswith('@"'):
            value = token[2:-1].replace('""', '"')
        elif token.startswith('"'):
            value = json.loads(token)
        elif token.startswith("new") and "{" in token:
            value = [int(n) for n in token.split("{")[1][:-1].split(",") if n.strip()]
        elif token.isdecimal():
            value = int(token)
        elif token == "null":
            value = None
        elif token.startswith(("Quality.", "QualitySource.", "Resolution.", "Modifier.")):
            value = token
        elif token in ("true", "false"):
            value = token == "true"
        else:
            raise ValueError()
        values.append(value)
        remainder = remainder[match.end():].strip()
        if remainder:
            if not remainder.startswith(","):
                raise ValueError()
            remainder = remainder[1:].lstrip()
            if remainder.startswith("Description = "):
                break
    return values

def quality(body, proper):
    sonarr = re.search(r"ParseAndVerifyQuality\(title, Quality\.(\w+), proper\)", body)
    if sonarr:
        name = sonarr[1].lower()
        exceptions = {
            "sdtv": ("tv", "480p", ""),
            "dvd": ("dvd", "480p", ""),
            "rawhd": ("tv", "1080p", "rawhd"),
            "unknown": ("", "", ""),
        }
        if name in exceptions:
            source, res, modifier = exceptions[name]
        else:
            source, res, modifier = re.fullmatch(r"(\D+)(\d+p)(.*)", name).groups()
            if source == "hdtv":
                source = "tv"
    else:
        radarr = re.search(
            r"ParseAndVerifyQuality\(title, QualitySource\.(\w+), (?:proper|false), "
            r"Resolution\.(\w+)(?:, Modifier\.(\w+))?\)", body,
        )
        if not radarr:
            return {}
        source, res, modifier = radarr.groups(default="")
        source = "" if source == "UNKNOWN" else source.lower()
        res = "" if res == "Unknown" else res[1:]
        modifier = modifier.lower()
    result = dict(source=source)
    if sonarr or res:
        result["resolution"] = res
    if sonarr or modifier:
        result["modifier"] = modifier
    # The verified helper checks Version 1/2. IsRepack is asserted separately.
    if isinstance(proper, bool):
        result["version"] = 2 if proper else 1
    return result

def project(file, method, body, args):
    title, *extra = args
    if not isinstance(title, str):
        return {}
    if file == "ExtendedQualityParserRegex":
        if ".Revision.Real.Should().Be(reality)" in body:
            return dict(real=extra[0])
        if ".Revision.Version.Should().Be(version)" in body:
            return dict(version=extra[0])
        if ".Resolution.Should().Be((int)Resolution.R2160p)" in body:
            return dict(resolution="2160p")
    if file == "QualityParserFixture":
        if method == "should_be_able_to_parse_repack":
            return dict(repack=extra[0], version=extra[1])
        if method == "should_be_able_to_parse_anime_version":
            return dict(version=extra[0])
        return quality(body, extra[0] if extra else None)
    if file == "AnimeVersionFixture" and method == "should_be_able_to_parse_repack":
        return dict(version=extra[0])
    if file == "LanguageParserFixture":
        # Match assertions on release languages, including membership-only predicates.
        langs = re.findall(r"\.Should\(\)\.Contain\(Language\.(\w+)\)", body)
        equivalent = re.search(r"\.Should\(\)\.BeEquivalentTo\(new\[\]\s*\{([^}]+)\}", body)
        if equivalent:
            langs = re.findall(r"Language\.(\w+)", equivalent[1])
        if langs:
            count = re.search(r"Languages\.Count\.Should\(\)\.Be\((\d+)\)", body)
            result = dict(language=langs)
            if count or equivalent:
                result["language_count"] = int(count[1]) if count else len(langs)
            return result
    if file == "ReleaseGroupParserFixture":
        if extra and "ParseReleaseGroup(title)" in body:
            return dict(group=extra[0])
        if "ParseReleaseGroup(title).Should().BeNull()" in body:
            return dict(group="")
    if file == "EditionParserFixture" and method == "should_parse_edition":
        return dict(edition=extra[0])
    if file in ("CrapParserFixture", "DailyEpisodeParserFixture"):
        if re.search(r"Parse(?:Movie)?Title\((?:title|fileName|postTitle)\)\.Should\(\)\.BeNull", body):
            return dict(rejected=True)
        if method.startswith("should_parse_daily_episode"):
            name, year, month, day, *part = extra
            result = dict(title=name, date=f"{year:04d}-{month:02d}-{day:02d}", episodes=[], absolute=[], pack=False)
            if part:
                result["daily_part"] = part[0]
            return result
    if file == "UnicodeReleaseParserFixture":
        if "XmlCleaner.ReplaceUnicode" in body:
            # These assertions are for the normalized test input. Leave them out
            # until its preprocessing can also be represented by this exporter.
            return {}
        if method == "should_parse_gm_team_releases_and_files":
            return dict(title=extra[0], absolute=[extra[1]], pack=False, group="GM-Team")
        if method == "should_parse_unicode_digits":
            return dict(title=extra[0], absolute=[extra[1]], pack=False)
    if file == "AnimeMetadataParserFixture":
        if method == "should_parse_releasegroup_and_hash":
            return dict(group=extra[0] or "", hash=extra[1] or "")
        if method == "should_parse_release_hashes_with_10b_or_8b":
            return dict(hash=extra[0] or "")
    if file == "ParserFixture":
        if method == "should_parse_movie_folder_name":
            # Folder mode uses a different cascade than release-title mode.
            return {}
        if method == "should_parse_tmdb_id":
            return dict(tmdb_id=extra[0])
        if method == "should_parse_imdb_in_title":
            return dict(imdb_id=extra[0])
        if method == "should_parse_hardcoded_subs":
            return dict(hardcoded_subs=extra[0] or "")
        if method == "should_not_parse_wrong_language_in_title":
            return dict(language=["Unknown"])

        if method in ("should_parse_movie_title", "should_parse_series_name", "should_remove_request_info_from_title"):
            return dict(title=extra[0])
        if method == "should_parse_movie_year":
            return dict(year=extra[0])
        if method == "should_parse_german_movie":
            return dict(title=extra[0], edition=extra[1], year=extra[2])
        if method.startswith("should_parse_anime_movie_title"):
            result = dict(title=extra[0], group=extra[1])
            if len(extra) == 3:
                result["year"] = extra[2]
            return result
    if method in ("should_parse_single_episode", "should_parse_japanese_variety_show_format",
                  "should_parse_multiple_episodes", "should_parse_full_season_release",
                  "should_parse_anime_season_packs"):
        name, season, *episodes = extra
        numbers = episodes[0] if episodes else []
        if isinstance(numbers, int):
            numbers = [numbers]
        return dict(title=name, season=season, episodes=numbers, absolute=[], pack=not numbers)
    if method in ("should_parse_mini_series_episode", "should_parse_korean_series_episode"):
        result = dict(title=extra[0], season=1, episodes=[extra[1]], absolute=[], pack=False)
        if len(extra) == 3:
            result["date"] = extra[2]
        return result
    if method == "should_parse_absolute_numbers":
        name, absolute, season, episode = extra
        return dict(title=name, absolute=[absolute], season=season, episodes=[episode] if episode else [], pack=False)
    if method == "should_parse_multi_episode_absolute_numbers":
        name, first, *last = extra
        numbers = list(range(first, (last[0] if last else first) + 1))
        return dict(title=name, absolute=numbers, episodes=[], pack=False)
    return {}

def quality_source_cases(source, app):
    family = re.search(r"public static object\[\] OtherSourceQualityParserCases\s*=\s*\{(.*?)\n        \};", source, re.S)
    if not family:
        raise ValueError("missing OtherSourceQualityParserCases")
    for row in re.finditer(r"new object\[\] \{(.*?)\}", family[1]):
        value, *enums = arguments(row[1].strip())
        line = source.count("\n", 0, family.start(1) + row.start()) + 1
        if app == "sonarr":
            expected = quality(f"ParseAndVerifyQuality(title, {enums[0]}, proper)", False)
        else:
            expected = quality(f"ParseAndVerifyQuality(title, {enums[0]}, false, {', '.join(enums[1:])})", False)
        for separator in "-. _":
            title = "My series S01E01 " + value.replace(" ", separator)
            yield title, expected, line


def main():
    inventories = {}
    for app, pin in PINS.items():
        repo = ROOT / "submodules" / app

        def git(*args):
            return subprocess.check_output(["git", "-C", repo, *args], text=True)

        if git("rev-parse", "HEAD").strip() != pin or git("rev-parse", "--show-toplevel").strip() != str(repo):
            raise SystemExit(f"{app}: expected checkout at {pin}; initialize the pinned submodule")
        inventory = inventories[app] = {}
        for filename in git("ls-tree", "-r", "--name-only", pin, DIRECTORY).splitlines():
            if not filename.endswith(".cs"):
                continue
            source = git("show", f"{pin}:{filename}").replace("\r\n", "\n")
            file = Path(filename).stem
            count = inventory[filename] = dict(inline=len(re.findall(r"^\s*\[TestCase\(", source, re.M)), exported=0)
            for method in METHOD.finditer(source):
                for offset, line in enumerate(method["attrs"].splitlines()):
                    line_number = source.count("\n", 0, method.start()) + 1 + offset
                    if not line.lstrip().startswith("[TestCase("):
                        continue
                    try:
                        stripped = line.strip()
                        args = arguments(stripped[len("[TestCase("):stripped.rindex(")]")])
                    except ValueError:
                        continue
                    expected = project(file, method["name"], method["body"], args)
                    if not expected:
                        continue
                    count["exported"] += 1
                    print(json.dumps(dict(app=app, file=filename, line=line_number,
                                          method=method["name"], title=args[0], expected=expected)))
            if file == "QualityParserFixture":
                generated = list(quality_source_cases(source, app))
                count["generated"] = len(generated)
                for title, expected, line in generated:
                    print(json.dumps(dict(app=app, file=filename, line=line, title=title,
                                          method="should_parse_quality_from_other_source",
                                          expected=expected)))
    for app, inventory in inventories.items():
        inline = sum(count["inline"] for count in inventory.values())
        exported = sum(count["exported"] for count in inventory.values())
        generated = sum(count.get("generated", 0) for count in inventory.values())
        print(f"{app}: {exported}/{inline} inline cases exported, {generated} generated cases", file=sys.stderr)
        for filename, count in inventory.items():
            if count["inline"] != count["exported"]:
                print(f"  {filename}: {count['exported']}/{count['inline']}", file=sys.stderr)

if __name__ == "__main__":
    main()
