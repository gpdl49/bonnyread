"""Set deployment-owned qBittorrent preferences while preserving other settings."""

import base64
import configparser
import hashlib
import os
from pathlib import Path

username = os.environ["QBITTORRENT_USERNAME"]
password = os.environ["QBITTORRENT_PASSWORD"]
if not username.isascii() or not username.isalnum() or not password.strip():
    raise SystemExit("The qBittorrent Web API credentials are incomplete or invalid")

os.umask(0o077)
path = Path("/config/qBittorrent/qBittorrent.conf")
path.parent.mkdir(parents=True, exist_ok=True)
config = configparser.ConfigParser(interpolation=None)
config.optionxform = str
config.read(path, encoding="utf-8")
salt = os.urandom(16)
key = hashlib.pbkdf2_hmac("sha512", password.encode(), salt, 100_000, 64)
digest = ":".join(base64.b64encode(part).decode() for part in (salt, key))

for section in ("LegalNotice", "BitTorrent", "Preferences"):
    if not config.has_section(section):
        config.add_section(section)
config["LegalNotice"]["Accepted"] = "true"
config["BitTorrent"].update({
    r"Session\DefaultSavePath": os.environ["QBITTORRENT_DOWNLOADS"],
    r"Session\Port": "50413",
    r"Session\UPnP": "false",
})
config["Preferences"].update({
    r"Connection\UPnP": "false",
    r"WebUI\Address": "*",
    r"WebUI\Port": "8080",
    r"WebUI\ServerDomains": os.environ["QBITTORRENT_WEB_HOSTS"],
    r"WebUI\AuthSubnetWhitelistEnabled": "false",
    r"WebUI\HostHeaderValidation": "true",
    r"WebUI\LocalHostAuth": "true",
    r"WebUI\UseUPnP": "false",
    r"WebUI\Username": username,
    r"WebUI\Password_PBKDF2": f'"@ByteArray({digest})"',
})

temporary = path.with_suffix(".tmp")
with temporary.open("w", encoding="utf-8") as stream:
    config.write(stream, space_around_delimiters=False)
temporary.replace(path)
