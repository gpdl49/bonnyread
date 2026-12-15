# SPDX-License-Identifier: GPL-3.0-or-later
"""Project the pinned Sonarr NUnit naming cases into the Go naming inputs.

Only the forms needed by this inventory are supported. Every Test/TestCase
has an ID even when it does not project to a call to the naming engine.
"""

import ntpath
from pathlib import PurePosixPath
import re


STRING = r"""(?:@"(?:[^"]|"")*"|"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*')"""
ATTR = rf"\[(?:{STRING}|[^\]\"'])*\]"
METHOD = re.compile(
    rf"(?m)^[ \t]{{8}}(?P<attrs>(?:{ATTR}\s+)*)"
    r"(?:public|private) void (?P<name>\w+)\((?P<params>[^\n]*)\)\s*"
    r"\{\n(?P<body>.*?)^ {8}\}", re.S,
)
ORGANIZER = "src/NzbDrone.Core/Organizer/"
QUALITY = "src/NzbDrone.Core/Qualities/Quality.cs"
ISO_LANGUAGES = "src/NzbDrone.Core/Parser/IsoLanguages.cs"
TESTS = "src/NzbDrone.Core.Test/OrganizerTests/"
SLOTS = {
    "SeriesFolderFormat": "ContainerFolder", "SeasonFolderFormat": "SeasonFolder",
    "SpecialsFolderFormat": "SpecialsFolder", "StandardEpisodeFormat": "FileStandard",
    "DailyEpisodeFormat": "FileDaily", "AnimeEpisodeFormat": "FileAnime",
}
COLON = dict(zip(("Delete", "Dash", "SpaceDash", "SpaceDashSpace", "Smart", "Custom"),
                 ("delete", "dash", "space_dash", "space_dash_space", "smart", "custom")))
RANGE = dict(zip(("Extend", "Duplicate", "Repeat", "Scene", "Range", "PrefixedRange"),
                 ("extend", "duplicate", "repeat", "scene", "range", "prefixed_range")))


def split(expr, delimiter=","):
    """Split a C# expression outside strings and balanced parentheses."""
    parts, start, depth = [], 0, 0
    for token in re.finditer(rf"{STRING}|[(){re.escape(delimiter)}]", expr):
        value = token[0]
        if value == "(":
            depth += 1
        elif value == ")":
            depth -= 1
        elif value == delimiter and depth == 0:
            parts.append(expr[start:token.start()].strip())
            start = token.end()
    parts.append(expr[start:].strip())
    return parts


def value(expr, env):
    expr = expr.strip()
    if expr.endswith(".AsOsAgnostic()"):
        return value(expr.removesuffix(".AsOsAgnostic()"), env)
    if expr in env:
        return env[expr]
    if expr in ("null", "true", "false", "string.Empty"):
        return {"null": None, "true": True, "false": False, "string.Empty": ""}[expr]
    if re.fullmatch(r"-?\d+", expr):
        return int(expr)
    if re.fullmatch(STRING, expr):
        if expr.startswith('@"'):
            return expr[2:-1].replace('""', '"')
        escapes = {"\\": "\\", '"': '"', "'": "'", "n": "\n", "r": "\r", "t": "\t", "0": "\0"}
        return re.sub(r"\\(?:u([0-9a-fA-F]{4})|U([0-9a-fA-F]{8})|(.))",
                      lambda m: chr(int(m[1] or m[2], 16)) if m[1] or m[2] else escapes[m[3]],
                      expr[1:-1])
    if expr.startswith('$"'):
        return re.sub(r"{([\w.]+)}", lambda m: str(value(m[1], env)), value(expr[1:], env))
    if match := re.fullmatch(r"([\w.]+)\.Replace\((.*)\)", expr):
        return value(match[1], env).replace(*(value(part, env) for part in split(match[2])))
    if match := re.fullmatch(r"Path.GetFileNameWithoutExtension\((.*)\)", expr):
        return stem(value(match[1], env))
    if match := re.fullmatch(r"string.Format\((.*)\)", expr, re.S):
        pattern, *args = [value(part, env) for part in split(match[1])]
        return pattern.format(*args)
    parts = split(expr, "+")
    if len(parts) > 1:
        return "".join(value(part, env) for part in parts)
    if re.fullmatch(r"(?:SeriesTypes|Quality|MultiEpisodeStyle|ColonReplacementFormat)\.\w+", expr):
        return expr.split(".")[1]
    raise ValueError("unsupported C# value expression")


def stem(path):
    return ntpath.splitext(ntpath.basename(path))[0] if path else ""


def as_relpath(path):
    return path.replace("\\", "/")


def bind_properties(code, var, kind, env):
    """Read explicit builder properties and later overrides in source order."""
    for block in re.finditer(rf"\b{var}\s*=\s*Builder<{kind}>.*?;", code, re.S):
        bind_builder_fields(block[0], env, var)
    for prop, expr in re.findall(rf"\b{var}\.(\w+)\s*=\s*([^;]+);", code):
        if prop not in ("MediaInfo",):
            env[f"{var}.{prop}"] = value(expr, env)


def settings(code, env, defaults):
    config = dict(defaults)
    for key, expr in re.findall(r"_namingConfig\.(\w+)\s*=\s*([^;]+);", code):
        config[key] = value(expr, env)
    options = {
        "Colon": COLON[config["ColonReplacementFormat"]],
        "CustomColon": config["CustomColonReplacementFormat"],
        "Illegal": "replace" if config["ReplaceIllegalCharacters"] else "delete",
        "RangeStyle": RANGE["Extend" if config["MultiEpisodeStyle"] == 0 else config["MultiEpisodeStyle"]],
    }
    return config, {SLOTS[key]: config[key] for key in SLOTS}, options


def field_values(env, prefix, source_names):
    return {dest: env[prefix + "." + name] for name, dest in source_names.items()
            if env.get(prefix + "." + name) is not None}


EPISODE_FIELDS = {"Title": "Title", "SeasonNumber": "Season", "EpisodeNumber": "Number",
                  "AbsoluteEpisodeNumber": "Absolute", "AirDate": "AirDate"}


def bind_builder_fields(block, env, prefix):
    for prop, expr in re.findall(rf"\.With\(\w+ => \w+\.(\w+) = ({STRING}|[^)]+)\)", block):
        env[f"{prefix}.{prop}"] = value(expr, env)


def project_episodes(setup, body, env):
    if build := re.search(r"Subject.BuildFileName\(new List<Episode>\s*{\s*([\w, ]+)\s*}", body):
        names = split(build[1].rstrip().rstrip(","))
        for name in names:
            bind_properties(setup + body, name, "Episode", env)
        return [field_values(env, name, EPISODE_FIELDS) for name in names]
    if "_episodes = new List<Episode>" in setup:
        blocks = re.findall(r"Builder<Episode>\.CreateNew\(\)(.*?)\.Build\(\)", setup, re.S)
        for index, block in enumerate(blocks):
            bind_builder_fields(block, env, str(index))
        for target, prop, expr in re.findall(r"_episodes(\[\d+\]|\.First\(\))\.(\w+) = ([^;]+);", body):
            index = "0" if target.startswith(".") else target[1:-1]
            env[f"{index}.{prop}"] = value(expr, env)
        first_only = "_episodes.Take(1)" in body or "{ _episodes.First() }" in body
        return [field_values(env, str(i), EPISODE_FIELDS) for i in range(1 if first_only else len(blocks))]
    if "var episodes = Builder<Episode>.CreateListOfSize(2)" in body:
        titles = re.findall(rf"\.With\(e => e.Title = ({STRING})\)", body)
        if len(titles) == 2:
            # The case only exercises the title list. Preserve NBuilder's
            # order with explicit numbering for the two episode inputs.
            env["episodes.First().Title"], env["episodes.Last().Title"] = [value(title, env) for title in titles]
            return [{"Number": i, "Title": value(title, env)} for i, title in enumerate(titles, 1)]
    raise ValueError("unsupported episode builder")


def project_media_languages(body, env, iso_codes):
    call = re.search(r"GivenMediaInfoModel\((.+?)\);", body)
    if not call:
        return None
    streams = {"audioLanguages": "AudioLanguages", "subtitles": "SubtitleLanguages"}
    media = {}
    for argument in split(call[1]):
        name, expr = argument.split(":", 1)
        if name not in streams:
            raise ValueError("unsupported MediaInfo stream")
        # Normalize the upstream stream facts for the naming model. The
        # renderer still filters, deduplicates, orders and quotes the list.
        codes = value(expr, env).split("/")
        media[streams[name]] = [iso_codes.get(code.lower(), code) for code in codes]
    return media


def project(name, setup, body, params, defaults, qualities, iso_codes):
    env = dict(params)
    code = setup + body
    for var, literal in re.findall(rf"\bvar (\w+) = ({STRING});", body):
        env[var] = value(literal, env)
    bind_properties(code, "_series", "Series", env)
    if group := re.search(rf"ReleaseGroup = ({STRING})", setup):
        env["_episodeFile.ReleaseGroup"] = value(group[1], env)
    for prop, literal in re.findall(r"\b_episodeFile\.(SceneName|RelativePath|Path|ReleaseGroup|ReleaseHash)\s*=\s*([^;]+);", code):
        env[f"_episodeFile.{prop}"] = value(literal, env)
    config, templates, options = settings(code, env, defaults)
    expected = re.search(r"\.Should\(\)\.Be\((.*?)\);", body, re.S)
    case = {"templates": templates, "options": options}
    if "Subject.RequiresAbsoluteEpisodeNumber()" in body:
        return dict(case, operation="requires_absolute",
                    expected_bool=".Should().BeTrue()" in body)
    if name.startswith("BuildFilePathFixture."):
        for var, expr in re.findall(r"\bvar (filename|seasonNumber|expectedPath) = ([^;]+);", body):
            env[var] = value(expr, env)
        series_builder = re.search(r"Builder<Series>.*?;", body, re.S)[0]
        series = value(re.search(rf"\.With\(s => s.Title = ({STRING})\)", series_builder)[1], env)
        root = value(re.search(rf"\.With\(s => s.Path = ({STRING})", body)[1], env)
        enabled = value(re.search(r"\.With\(s => s.SeasonFolder = (\w+)\)", body)[1], env)
        config, templates, options = settings(body, env, defaults)
        # The pinned tests build under an absolute series path and disable
        # rename. Render the relative path using the supplied original title.
        templates["ContainerFolder"] = ntpath.basename(root)
        templates["FileStandard"] = "{Original Title}"
        expected = ntpath.relpath(env["expectedPath"], ntpath.dirname(root))
        return dict(case, templates=templates, options=options, operation="path",
                    extension=value(re.search(r"BuildFilePath\([^\n]+, ([^,]+)\)\.Should", body)[1], env),
                    tv={"Series": {"Title": series}, "Episodes": [{"Season": env["seasonNumber"]}],
                        "File": {"OriginalReleaseTitle": env["filename"]}},
                    season_folder=enabled, expected=as_relpath(expected))
    if not expected:
        raise ValueError("no supported assertion")

    if name.startswith(("GetSeriesFolderFixture.", "GetSeasonFolderFixture.")):
        env["_series.Title"] = env["seriesTitle"]
    if inline_title := re.search(rf"new Series {{ Title = ({STRING}) }}", body):
        env["_series.Title"] = value(inline_title[1], env)
    series = field_values(env, "_series", {"Title": "Title", "Year": "Year", "ImdbId": "IMDbID",
                                          "TvdbId": "TVDBID", "TvMazeId": "TVMazeID", "TmdbId": "TMDbID"})
    series["Type"] = env.get("_series.SeriesType", "Standard").lower()
    case["tv"] = {"Series": series}

    if "Subject.GetSeriesFolder(" in body:
        case.update(operation="series_folder")
    elif match := re.search(r"Subject.GetSeasonFolder\(\w+, ([\w]+)", body):
        case.update(operation="season_folder", season=value(match[1], env))
    elif "FileNameBuilder.CleanFileName(" in body:
        case.update(operation="clean", tv={"Series": {"Title": env["name"]}})
    else:
        episodes = project_episodes(setup, body, env)
        file = field_values(env, "_episodeFile", {"SceneName": "OriginalReleaseTitle",
                                                "ReleaseGroup": "ReleaseGroup", "ReleaseHash": "ReleaseHash"})
        if quality := re.search(r"new QualityModel\(Quality\.(\w+)\)", setup):
            file["QualityTitle"] = qualities[quality[1]]
        if quality := re.search(r"_episodeFile.Quality.Quality = Quality\.(\w+);", body):
            file["QualityTitle"] = qualities[quality[1]]
        if "GivenProper();" in body:
            if series["Type"] == "anime":
                revision = re.search(r"Revision.Version = (\d+);", setup + env.get("_given_proper", ""))[1]
                file["QualityRevision"] = "v" + revision
            else:
                file["QualityProper"] = True
        file["QualityReal"] = "GivenReal();" in body
        current = stem(env.get("_episodeFile.RelativePath") or env.get("_episodeFile.Path"))
        file["OriginalFilename"] = current
        if media := project_media_languages(body, env, iso_codes):
            file["MediaInfo"] = media
        if "_customFormats)" in body:
            formats = re.findall(rf"Name = ({STRING}),\s*IncludeCustomFormatWhenRenaming = (true|false)", setup)
            file["CustomFormats"] = [value(title, env) for title, include in formats if include == "true"]
        if not config["RenameEpisodes"]:
            # Model Sonarr's choice of fallback value at the boundary where the
            # caller supplies the original stem; keep the renderer under test.
            templates["FileStandard"] = "{Original Title}"
        case["tv"].update(Episodes=episodes, File=file)
        case.update(operation="file")
        if match := re.search(rf"BuildFileName\(_episodes, _series, _episodeFile, ({STRING})\)", body):
            case["extension"] = value(match[1], env)

    case["expected"] = as_relpath(value(expected[1], env))
    return case


def extract(manifest, sources, pending):
    config_source = sources[ORGANIZER + "NamingConfig.cs"]
    defaults = {prop: value(expr, {}) for prop, expr in re.findall(
        r"^\s+(\w+) = ([^\n]+?)(?:,)?$", config_source, re.M)}
    qualities = {key: value(title, {}) for key, title in re.findall(
        rf"public static Quality (\w+) => new Quality\(\d+,\s*({STRING}),", sources[QUALITY])}
    iso_codes = {long: short for short, long in re.findall(
        r'new IsoLanguage\("([a-z]+)", "[a-z]*", "([a-z]+)", Language\.', sources[ISO_LANGUAGES])}
    cases = []
    used_rules = set()
    for path, source in sources.items():
        if not path.startswith(TESTS):
            continue
        methods = list(METHOD.finditer(source))
        setup = next((m["body"] for m in methods if "[SetUp]" in m["attrs"]), "")
        given_proper = next((m["body"] for m in methods if m["name"] == "GivenProper"), "")
        recognized = 0
        for method in methods:
            attrs = method["attrs"]
            rows = re.findall(rf"\[TestCase\(((?:{STRING}|[^\])\"'])*)\)\]", attrs)
            recognized += len(rows) + attrs.count("[Test]")
            if not rows and "[Test]" not in attrs:
                continue
            # NUnit uses the explicit cases when [Test] also marks the method.
            if not rows:
                rows = [""]
            label = f"{PurePosixPath(path).stem}.{method['name']}"
            params = [part.rsplit(" ", 1)[-1] for part in split(method["params"])] if method["params"] else []
            for index, row in enumerate(rows, 1):
                case_id = label + (f"/{index}" if row else "")
                if "[Ignore(" in attrs:
                    cases.append({"id": case_id, "skip": "NUnit Ignore at the pinned revision"})
                    continue
                if case_id in pending:
                    used_rules.add(case_id)
                    cases.append({"id": case_id, "pending": pending[case_id]})
                    continue
                try:
                    arguments = [value(expr, {}) for expr in split(row)] if row else []
                    env = dict(zip(params, arguments, strict=True))
                    env["_given_proper"] = given_proper
                    case = project(label, setup, method["body"], env, defaults, qualities, iso_codes)
                except (ValueError, KeyError, TypeError, AttributeError, IndexError) as error:
                    # Never include a C# value in the diagnostic emitted by CI.
                    raise ValueError(f"{case_id}: unsupported pinned fixture projection ({type(error).__name__})") from None
                cases.append(dict(case, id=case_id))
        marks = len(re.findall(r"(?m)^\s*\[(?:Test\]|TestCase\()", source))
        if recognized != marks:
            raise ValueError(f"test inventory mismatch for {path}: {recognized} of {marks} attributes")
    if used_rules != pending.keys():
        raise ValueError("unused rules in the Sonarr pending inventory")
    if len(cases) != manifest["case_count"] or len({c["id"] for c in cases}) != len(cases):
        raise ValueError("Sonarr case inventory differs from the manifest")
    return {"commit": manifest["commit"], "cases": cases}
