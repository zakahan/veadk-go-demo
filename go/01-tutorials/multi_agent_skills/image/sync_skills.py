#!/usr/bin/env python3
"""Read bootstrap JSON (including short-lived STS) from stdin; emit only a Skill catalog."""
import datetime as dt
import hashlib
import hmac
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import stat
import sys
import tempfile
import urllib.parse
import urllib.request
import zipfile

SHARED_DIR = Path("/home/gem/shared")

MAX_ZIP = 100 * 1024 * 1024
MAX_EXTRACTED = 500 * 1024 * 1024


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def list_skills(cfg):
    """AgentKit's unpaginated Skill Space listing; reject incomplete results."""
    body = json.dumps({"SkillSpaceId": cfg["space_id"], "InnerTags": {"source": "sandbox"}},
                      separators=(",", ":")).encode()
    endpoint = urllib.parse.urlsplit(cfg["api_endpoint"])
    if endpoint.scheme != "https" or endpoint.path not in ("", "/") or endpoint.query or endpoint.username:
        raise ValueError("invalid API endpoint")
    query = "Action=ListSkillsBySpaceId&Version=2025-10-30"
    stamp = dt.datetime.now(dt.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    digest = hashlib.sha256(body).hexdigest()
    headers = {"content-type": "application/json", "host": endpoint.netloc,
               "x-date": stamp, "x-content-sha256": digest,
               "x-security-token": cfg["session_token"]}
    names = ";".join(sorted(headers))
    canonical = "\n".join(["POST", "/", query,
                           "".join(k + ":" + headers[k] + "\n" for k in sorted(headers)), names, digest])
    scope = "/".join([stamp[:8], cfg["region"], cfg["service"], "request"])
    message = "\n".join(["HMAC-SHA256", stamp, scope, hashlib.sha256(canonical.encode()).hexdigest()])
    key = cfg["secret_key"].encode()
    for part in scope.split("/") + [message]:
        key = hmac.new(key, part.encode(), hashlib.sha256).digest()
    headers["Authorization"] = "HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s" % (
        cfg["access_key"], scope, names, key.hex())
    req = urllib.request.Request(cfg["api_endpoint"].rstrip("/") + "/?" + query, data=body, headers=headers)
    with urllib.request.build_opener(NoRedirect).open(req, timeout=30) as response:
        raw = response.read(4 * 1024 * 1024 + 1)
    if len(raw) > 4 * 1024 * 1024:
        raise ValueError("Skill list too large")
    response = json.loads(raw)
    if response.get("ResponseMetadata", {}).get("Error"):
        raise ValueError("Skill Space request rejected")
    result = response["Result"]
    items = result["Items"]
    if not isinstance(items, list) or result.get("TotalCount", len(items)) != len(items):
        raise ValueError("incomplete Skill list")
    return items


def download(cfg, item, target):
    import tos
    client = tos.TosClientV2(cfg["access_key"], cfg["secret_key"], security_token=cfg["session_token"],
                            endpoint=cfg["tos_endpoint"], region=cfg["region"],
                            connection_time=10, socket_timeout=30)
    try:
        stream = client.get_object(item["BucketName"], item["TosPath"])
        total = 0
        with target.open("wb") as output:
            while True:
                chunk = stream.read(1024 * 1024)
                if not chunk:
                    break
                total += len(chunk)
                if total > MAX_ZIP:
                    raise ValueError("Skill ZIP too large")
                output.write(chunk)
    finally:
        client.close()


def extract(archive, target):
    with zipfile.ZipFile(archive) as package:
        members = package.infolist()
        if len(members) > 10000 or sum(x.file_size for x in members) > MAX_EXTRACTED:
            raise ValueError("Skill archive exceeds extraction limits")
        for member in members:
            path = PurePosixPath(member.filename)
            kind = stat.S_IFMT(member.external_attr >> 16)
            if path.is_absolute() or ".." in path.parts or "\\" in member.filename or kind not in (0, stat.S_IFREG, stat.S_IFDIR):
                raise ValueError("unsafe archive member")
        package.extractall(target)
        # Preserve executable scripts after validating that all entries are regular files/directories.
        for member in members:
            if not member.is_dir() and member.external_attr >> 16 & 0o111:
                (target / member.filename).chmod(0o755)
    if (target / "SKILL.md").is_file():
        return target
    roots = list(target.rglob("SKILL.md"))
    if len(roots) != 1:
        raise ValueError("archive must contain one Skill root")
    return roots[0].parent


def sync(cfg):
    if not cfg.get("session_token") or not re.fullmatch(r"ss-[A-Za-z0-9_-]+", cfg["space_id"]):
        raise ValueError("STS and a valid Skill Space ID are required")
    work = Path(cfg["work_dir"])
    if not work.is_absolute() or work == Path("/"):
        raise ValueError("invalid work directory")
    work.mkdir(parents=True, exist_ok=True)
    SHARED_DIR.mkdir(parents=True, exist_ok=True)
    dest = work / "skills"
    marker = dest / ".catalog.json"
    if marker.is_file():
        saved = json.loads(marker.read_text())
        if saved["space_id"] == cfg["space_id"]:
            return {"catalog": saved["catalog"]}
        raise ValueError("workspace already belongs to another Skill Space")
    if dest.exists():
        raise ValueError("unmanaged skills directory already exists")
    # Publish only after every download/extraction succeeds; failed runs leave no partial Skill set.
    with tempfile.TemporaryDirectory(prefix=".skill-stage-", dir=work) as temporary:
        stage = Path(temporary)
        ready = stage / "ready"
        ready.mkdir()
        catalog, names = [], set()
        for i, item in enumerate(list_skills(cfg)):
            name = item["Name"]
            if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]*", name) or name in names:
                raise ValueError("invalid or duplicate Skill name")
            names.add(name)
            archive = stage / (str(i) + ".zip")
            download(cfg, item, archive)
            root = extract(archive, stage / (str(i) + "-unpack"))
            shutil.move(str(root), ready / name)
            catalog.append({"name": name, "description": item.get("Description", ""),
                            "path": str(dest / name)})
        (ready / ".catalog.json").write_text(json.dumps({"space_id": cfg["space_id"], "catalog": catalog}))
        ready.rename(dest)
    return {"catalog": catalog}


if __name__ == "__main__":
    try:
        print(json.dumps(sync(json.load(sys.stdin)), ensure_ascii=False))
    except Exception:
        # SDK errors may contain credentials, request URLs or signed headers.
        print("Skill synchronization failed", file=sys.stderr)
        sys.exit(1)
