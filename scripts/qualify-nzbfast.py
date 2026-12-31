#!/usr/bin/env python3
"""Exercise the first-live workflow against a specified NZBFast release."""

import argparse
import base64
import contextlib
import http.client
import http.cookiejar
import http.server
import json
import os
import re
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request


ROOT = Path(__file__).resolve().parents[1]
MANIFEST = ROOT / "internal/domain/downloads/nzbfast/qualification.json"
RELEASE = r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)"
IMAGE = re.compile(rf"nzbfast/nzbfast:({RELEASE})@sha256:[0-9a-f]{{64}}")


def qualification_images():
    images = json.loads(MANIFEST.read_text())["images"]
    matches = [IMAGE.fullmatch(image) for image in images]
    if not matches or not all(matches):
        raise ValueError("invalid NZBFast qualification images")
    versions = [tuple(map(int, match[1].split("."))) for match in matches]
    if versions != sorted(set(versions), reverse=True):
        raise ValueError("NZBFast qualification images must be newest first")
    return images


def prepare_fixture(directory):
    # The embedded smoke clip is a one-second sample. Generate a sparse,
    # feature-length video so qualification exercises the production sample gate.
    directory = directory.resolve()
    directory.mkdir()
    media = directory / "lantern-harbor.mp4"
    subprocess.run([
        "ffmpeg", "-nostdin", "-loglevel", "error", "-f", "lavfi",
        "-i", "color=black:s=160x90:r=1/60", "-t", "7200",
        "-c:v", "libx264", "-pix_fmt", "yuv420p", str(media),
    ], check=True)
    embedded = ROOT / "internal/platform/fixture/lantern-harbor.mp4"
    if not embedded.is_file():
        # Go ignores an overlay entry for a file that no package embeds.
        raise RuntimeError(f"embedded fixture not found: {embedded}")
    overlay = directory / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {str(embedded): str(media)}}))



def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def eventually(check, timeout=80):
    until = time.monotonic() + timeout
    while time.monotonic() < until:
        try:
            result = check()
            if result:
                return result
        except (OSError, urllib.error.URLError, http.client.HTTPException):
            pass
        time.sleep(0.15)
    raise RuntimeError("timed out waiting for " + check.__name__)


def request(url, *, opener=urllib.request, data=None, method=None, headers=None, status=200):
    encoded = None if data is None else json.dumps(data).encode()
    message = urllib.request.Request(url, encoded, headers or {}, method=method)
    if encoded is not None:
        message.add_header("Content-Type", "application/json")
    with opener.open(message, timeout=3) if opener != urllib.request else opener.urlopen(message, timeout=3) as response:
        if response.status != status:
            raise RuntimeError(f"unexpected HTTP status {response.status} for {urllib.parse.urlsplit(url).path}")
        body = response.read()
        return None if not body else json.loads(body)


class FixtureCookiePolicy(http.cookiejar.DefaultCookiePolicy):
    """Model a browser's loopback exception only at this fixture's origin."""

    def __init__(self, origin):
        super().__init__()
        self.origin = urllib.parse.urlsplit(origin)
        if self.origin.scheme != "http" or self.origin.hostname != "127.0.0.1":
            raise ValueError("expected the qualification app's HTTP loopback origin")

    def return_ok_secure(self, cookie, request):
        target = urllib.parse.urlsplit(request.get_full_url())
        if (target.scheme, target.netloc) == (self.origin.scheme, self.origin.netloc):
            return True
        return super().return_ok_secure(cookie, request)


def launch(stack, args, options, log_path, *, cwd=None):
    log = stack.enter_context(log_path.open("wb"))
    process = subprocess.Popen(args, env=options, stdout=log, stderr=log, cwd=cwd)
    stack.callback(stop, process)
    return process


def stop(process):
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=10)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)


@contextlib.contextmanager
def add_proxy(nzb_port):
    class Proxy(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *_):
            return

        def do_GET(self):
            self.forward()

        def do_POST(self):
            self.forward()

        def forward(self):
            query = urllib.parse.parse_qs(urllib.parse.urlsplit(self.path).query)
            body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
            forwarded = {
                key: value for key, value in self.headers.items()
                if key.lower() not in ("connection", "host")
            }
            connection = http.client.HTTPConnection("127.0.0.1", nzb_port, timeout=10)
            try:
                connection.request(self.command, self.path, body=body, headers=forwarded)
                upstream = connection.getresponse()
                result = upstream.read()
                if query.get("mode") == ["addfile"]:
                    with self.server.lock:
                        self.server.add_count += 1
                        if self.server.add_count == 1 and json.loads(result).get("status") is True:
                            self.server.add_receipt = json.loads(result)
                            self.server.received.set()
                            self.close_connection = True
                            return
                self.send_response(upstream.status)
                self.send_header("Content-Length", str(len(result)))
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(result)
            finally:
                connection.close()

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Proxy)
    server.received = threading.Event()
    server.lock = threading.Lock()
    server.add_count = 0
    server.add_receipt = None
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield server
    finally:
        server.shutdown()
        server.server_close()
        thread.join(timeout=2)


def run(args, root):
    root = root.resolve()
    state, downloads, library, config, watch, spool = [
        root / name for name in ("state", "downloads", "library", "config", "watch", "temporary")
    ]
    for directory in (state, downloads, library, config, watch, spool):
        directory.mkdir()
    owner_password, indexer_key, nntp_password, nzb_key = [secrets.token_hex(20) for _ in range(4)]
    for name, value in (("owner-password", owner_password), ("indexer-key", indexer_key), ("nzb-key", nzb_key)):
        secret = root / name
        secret.touch(mode=0o600)
        secret.write_text(value)
    ports = set()
    while len(ports) < 4:
        ports.add(free_port())
    br_port, nzb_port, fixture_port, nntp_port = sorted(ports)
    origin = f"http://127.0.0.1:{br_port}"
    fixture = f"http://127.0.0.1:{fixture_port}"
    nzb = f"http://127.0.0.1:{nzb_port}"
    version = subprocess.run([args.nzbfast, "--version"], capture_output=True, text=True, check=True)
    if version.stdout.strip() != f"nzbfast {args.version}":
        raise RuntimeError(f"qualifier requires the NZBFast v{args.version} binary")

    (config / "config.json").write_text(json.dumps({"servers": [{
        "host": "127.0.0.1", "port": nntp_port, "tls": False, "enabled": True,
        "username": "fixture", "password": nntp_password, "connections": 1, "level": 0,
    }]}))
    settings = dict.fromkeys(("auto_rename", "rename_junk", "rename_media_only", "rename_from_nzb",
        "early_file_publish", "write_through", "heal_auto", "refeed_nzb", "alt_auto_search",
        "alt_auto_switch", "identity_lookup", "index_enabled", "spot_enabled",
        "watchlist_external", "update_checks"), False)
    settings.update(out_dir=str(downloads), watch=str(watch), categories="bonnyread-movies",
        cat_meta={"bonnyread-movies": {"dir": "bonnyread-movies", "nzb_name": False}},
        smart_folders=[], library_cats=[], move_completed="", move_completed_cats="",
        write_through_cats="", pre_queue_script="", script="", dupe_action="pause", dupe_scope="exact",
        history_keep_count=0, history_keep_secs=0, apikey=nzb_key)
    (config / "settings.json").write_text(json.dumps(settings))
    clean = {
        "PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(root),
        "XDG_CONFIG_HOME": str(config), "XDG_DATA_HOME": str(state),
        "XDG_STATE_HOME": str(state), "XDG_CACHE_HOME": str(spool), "TMPDIR": str(spool),
    }
    nzenv = dict(clean, NZBFAST_CONFIG=str(config / "config.json"), NZBFAST_APIKEY=nzb_key)
    command = [args.nzbfast, "serve", "--bind", "127.0.0.1", "--port", str(nzb_port),
               "--out", str(downloads), "--watch", str(watch)]

    with contextlib.ExitStack() as stack, add_proxy(nzb_port) as proxy:
        fenv = dict(clean, BONNYREAD_FIXTURE_INDEXER_KEY=indexer_key, BONNYREAD_FIXTURE_NNTP_USER="fixture",
                    BONNYREAD_FIXTURE_NNTP_PASSWORD=nntp_password)
        launch(stack, [args.fixture, "-http", f"127.0.0.1:{fixture_port}",
                       "-nntp", f"127.0.0.1:{nntp_port}", "-origin", fixture], fenv, root / "fixtures.log")
        def fixture_up():
            with urllib.request.urlopen(fixture + "/livez", timeout=2) as response:
                return response.status == 204
        eventually(fixture_up)
        daemon = launch(stack, command, nzenv, root / "nzbfast.log", cwd=config)
        def native(mode, **parameters):
            query = urllib.parse.urlencode(dict(mode=mode, output="json", **parameters))
            return request(nzb + "/api?" + query, headers={"X-Api-Key": nzb_key})
        def rpc(method, *parameters):
            auth = base64.b64encode(f"bonnyread:{nzb_key}".encode()).decode()
            result = request(nzb + "/jsonrpc", headers={"Authorization": f"Basic {auth}"},
                             data={"jsonrpc": "2.0", "method": method, "params": parameters, "id": 1})
            if result["id"] != 1 or result.get("error") is not None:
                raise RuntimeError("NZBFast JSON-RPC qualification call failed")
            return result["result"]

        def marker_in_queue(marker, client_id):
            queue = native("queue", limit=500)["queue"]
            return (queue["noofslots"] == queue["noofslots_total"] == len(queue["slots"])
                    and any(row["filename"] == marker and row["nzo_id"] == client_id
                            and row["cat"] == "bonnyread-movies" for row in queue["slots"]))

        def verify_marker_history(marker, client_id):
            expected_storage = downloads / "bonnyread-movies" / marker
            for selector in ({"search": marker, "limit": 500}, {"nzo_ids": client_id}):
                history = native("history", **selector)["history"]
                slots = history["slots"]
                if (history["noofslots"] != 1 or len(slots) != 1 or slots[0]["status"] != "Completed"
                        or slots[0]["name"] != marker or slots[0]["nzo_id"] != client_id
                        or slots[0]["category"] != "bonnyread-movies"
                        or Path(slots[0]["storage"]) != expected_storage
                        or not expected_storage.is_dir()):
                    raise RuntimeError("NZBFast history does not prove the UUID payload path")
            return expected_storage

        def nzb_up():
            return native("version").get("nzbfast") == args.version
        eventually(nzb_up)
        live = native("get_config")["config"]["nzbfast"]
        if live["out_dir"] != str(downloads) or live["servers"][0]["host"] != "127.0.0.1":
            raise RuntimeError("NZBFast is outside the expected isolated fixture layout")
        native("pause")

        benv = dict(clean, BONNYREAD_STATE_DIR=str(state), BONNYREAD_DOWNLOAD_DIR=str(downloads),
                BONNYREAD_LIBRARY_DIR=str(library), BONNYREAD_INDEXER_URL=fixture,
                BONNYREAD_INDEXER_KEY_FILE=str(root / "indexer-key"),
                BONNYREAD_NZBFAST_URL=f"http://127.0.0.1:{proxy.server_port}",
                BONNYREAD_NZBFAST_KEY_FILE=str(root / "nzb-key"),
                # This test checks retained history after restarting NZBFast.
                BONNYREAD_NZBFAST_REMOVE_COMPLETED="false",
                BONNYREAD_BOOTSTRAP_OWNER_USERNAME="owner", BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE=str(root / "owner-password"),
                BONNYREAD_BASE_URL=origin, BONNYREAD_HTTP_ADDR=f"127.0.0.1:{br_port}")
        app = launch(stack, [args.bonnyread], benv, root / "bonnyread.log")
        session = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(
            http.cookiejar.CookieJar(policy=FixtureCookiePolicy(origin))))
        def endpoint(suffix, *, data=None, key=None, method=None, status=200):
            headers = {"Origin": origin}
            if key:
                headers["Idempotency-Key"] = key
            return request(origin + "/api/v1" + suffix, opener=session, data=data,
                           method=method, headers=headers, status=status)
        def app_up():
            return endpoint("/meta")["setupComplete"]
        eventually(app_up)
        endpoint("/auth/login", data={"username": "owner", "password": owner_password}, status=204)
        item = endpoint("/items", data={"metadataId": "fixture:lantern-harbor"}, status=201)
        search = endpoint("/searches", data={"itemId": item["id"]}, key="qualification-search", status=202)
        results_path = f"/searches/{search['searchId']}/results"
        def search_results():
            return endpoint(results_path)["items"]
        results = eventually(search_results)
        accepted = [entry for entry in results if entry["accepted"]]
        if len(accepted) != 1 or len(results) != 2 or not all(entry["reasons"] for entry in results):
            raise RuntimeError("release profile returned unexpected verdicts")
        grab = results_path + "/" + accepted[0]["id"] + "/grab"
        job = endpoint(grab, method="POST", key="qualification-grab", status=202)
        if not proxy.received.wait(timeout=20):
            raise RuntimeError("native NZBFast did not acknowledge the fixture NZB")
        app.kill()
        app.wait(timeout=5)
        marker = job["target"]["id"]
        client_id = proxy.add_receipt["nzo_ids"][0]
        if not marker_in_queue(marker, client_id):
            raise RuntimeError("NZBFast queue did not expose the acknowledged UUID and category")
        if list(library.rglob("*.mp4")):
            raise RuntimeError("a paused queue row authorized early import")
        native("queue", name="pause", value=client_id)
        # Restart while the fixture is still queued and paused. The same
        # marker and ID must survive even before there is a history row.
        stop(daemon)
        daemon = launch(stack, command, nzenv, root / "nzbfast-queue-restart.log", cwd=config)
        eventually(nzb_up)
        if not marker_in_queue(marker, client_id):
            raise RuntimeError("NZBFast restart changed the queued UUID or ID")
        native("queue", name="resume", value=client_id)
        native("resume")
        def native_finished():
            return any(row["status"] == "Completed"
                       for row in native("history", nzo_ids=client_id)["history"]["slots"])
        eventually(native_finished, 155)
        storage = verify_marker_history(marker, client_id)
        # Verify the native output before import can release its media
        # source. Keep a fixture sidecar to demonstrate file custody across
        # the later history deletions.
        retained = storage / ".qualification-retained"
        retained.write_text("synthetic retained payload")
        app = launch(stack, [args.bonnyread], benv, root / "bonnyread-restart.log")
        eventually(app_up)
        if endpoint(grab, method="POST", key="qualification-grab", status=202) != job:
            raise RuntimeError("durable grab response changed after process restart")
        def import_finished():
            return next((row for row in endpoint("/activity")["items"] if row["id"] == marker and row["phase"] == "imported"), None)
        imported = eventually(import_finished, 155)
        if imported["clientId"] != proxy.add_receipt["nzo_ids"][0] or proxy.add_count != 1:
            raise RuntimeError("reconciliation changed the observed client ID or repeated addfile")
        placed = list(library.rglob("*.mp4"))
        if len(placed) != 1 or placed[0].read_bytes() != Path(args.media).read_bytes():
            raise RuntimeError("unexpected imported movie content or placement count")
        before = placed[0].stat()
        verify_marker_history(marker, client_id)
        stop(daemon)
        daemon = launch(stack, command, nzenv, root / "nzbfast-restart.log", cwd=config)
        eventually(nzb_up)
        storage = verify_marker_history(marker, client_id)
        if not isinstance(rpc("status")["UpTimeSec"], int):
            raise RuntimeError("NZBFast did not expose integer uptime for the restart guard")
        nzb_id = int(client_id.removeprefix("SABnzbd_nzo_nzbfast"))
        if not rpc("editqueue", "HistoryDelete", "", [nzb_id]):
            raise RuntimeError("could not hide the qualification history row")
        hidden = rpc("history", True)
        if (any(row["NZBID"] == nzb_id for row in rpc("history", False))
                or not any(row["NZBID"] == nzb_id and row["NZBName"] == marker
                           and Path(row["DestDir"]) == storage for row in hidden)):
            raise RuntimeError("NZBFast hidden history no longer protects the UUID payload")
        if not rpc("editqueue", "HistoryFinalDelete", "", [nzb_id]):
            raise RuntimeError("could not erase the qualification history row")
        if (any(row["NZBID"] == nzb_id for row in rpc("history", True))
                or retained.read_text() != "synthetic retained payload"):
            raise RuntimeError("erasing history did not leave the fixture payload unlisted on disk")
        existing = library / "pre-existing"
        existing.mkdir()
        video = existing / placed[0].name
        shutil.copyfile(placed[0], video)
        video_before = video.stat()
        sidecar = existing / "fixture.nfo"
        sidecar.write_text("unchanged test sidecar")
        endpoint("/library/reindex", method="POST", key="qualification-reindex", status=202)
        def reindexed():
            files = endpoint("/items")["items"][0]["files"]
            return len(files) == 2 and any(value["source"] == "reindex" for value in files)
        eventually(reindexed)
        if placed[0].stat().st_ino != before.st_ino or video.stat().st_mtime_ns != video_before.st_mtime_ns:
            raise RuntimeError("reindex or reconciliation rewrote a media file")
        if sidecar.read_text() != "unchanged test sidecar":
            raise RuntimeError("reindex rewrote the synthetic sidecar")
        print(f"Qualified NZBFast v{args.version}: authenticated workflow, native add and lost reply, Bonnyread SIGKILL/restart, exact association, one placement, NZBFast queue and history restarts, UUID storage, hidden and erased history, and in-place reindex.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--list-images", action="store_true", help="Print the digest-pinned images in the qualification manifest")
    mode.add_argument("--prepare-fixture", type=Path, metavar="DIR",
                      help="Generate synthetic media and a Go overlay for building cmd/fixture")
    mode.add_argument("--version", help="Expected NZBFast release (for example, 1.2.3)")
    parser.add_argument("--nzbfast", type=Path)
    parser.add_argument("--bonnyread", type=Path)
    parser.add_argument("--fixture", type=Path)
    parser.add_argument("--media", type=Path, help="The media embedded in the fixture with the Go overlay")
    parser.add_argument("--evidence-dir", type=Path, help="Use an empty new directory to retain process logs and fixture files")
    opts = parser.parse_args()
    if opts.list_images:
        print(*qualification_images(), sep="\n")
        parser.exit()
    if opts.prepare_fixture:
        prepare_fixture(opts.prepare_fixture)
        parser.exit()
    opts.version = opts.version.removeprefix("v")
    if not re.fullmatch(RELEASE, opts.version):
        parser.error("--version must be a stable NZBFast release")
    for name in ("nzbfast", "bonnyread", "fixture", "media"):
        path = getattr(opts, name)
        if path is None:
            parser.error(f"--{name} is required with --version")
        setattr(opts, name, path.resolve())
    if opts.evidence_dir:
        opts.evidence_dir.mkdir(mode=0o700)
        run(opts, opts.evidence_dir)
    else:
        with tempfile.TemporaryDirectory(prefix="bonnyread-nzbfast-") as temporary:
            run(opts, Path(temporary))
