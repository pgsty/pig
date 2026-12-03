#!/usr/bin/env python3
"""Verify bundled repository certificates, or refresh them from their pinned publishers."""

import argparse
from datetime import datetime, timedelta, timezone
import json
from pathlib import Path
import re
import subprocess
import tempfile

ASSETS = Path(__file__).resolve().parents[1] / "cli/repo/assets"
ARMOR = re.compile(
    rb"(?:-----BEGIN PGP PUBLIC KEY BLOCK-----\n"
    rb"(?:(?!-----)[^\n]*\n)*-----END PGP PUBLIC KEY BLOCK-----\s*)+"
)


def verify(key, data, home):
    if not ARMOR.fullmatch(data):
        raise ValueError("expected ASCII-armored public key blocks")
    output = subprocess.run(
        ["gpg", "--no-options", "--batch", "--homedir", home, "--with-colons",
         "--list-options", "show-unusable-subkeys", "--show-keys"],
        input=data, capture_output=True, check=True,
    ).stdout.decode().splitlines()
    fingerprints = []
    now = datetime.now(timezone.utc)
    for i, line in enumerate(output):
        fields = line.split(":")
        if fields[0] in ("sec", "ssb"):
            raise ValueError("contains secret key material")
        if fields[0] == "pub":
            if fields[1] in ("r", "e") or not output[i + 1].startswith("fpr:"):
                raise ValueError("revoked, expired or unidentified primary key")
            fingerprints.append(output[i + 1].split(":")[9])
            # GnuPG's upper-case S counts usable signing keys across this certificate.
            if "S" not in fields[11]:
                raise ValueError(f"no usable signing key on certificate {fingerprints[-1]}")
            label = key["id"]
        elif fields[0] == "sub" and "s" in fields[11]:
            label = f"{key['id']} signing subkey {fields[4]}"
            if fields[1] in ("r", "e"):
                print(f"{label} is {'revoked' if fields[1] == 'r' else 'expired'}")
                continue
        else:
            continue
        if fields[6]:
            expires = datetime.fromtimestamp(int(fields[6]), timezone.utc)
            if expires - now < timedelta(days=45):
                print(f"{label} expires {expires.date()}")
    if not fingerprints or sorted(fingerprints) != sorted(key["fingerprints"]):
        raise ValueError(f"unexpected primary fingerprints {fingerprints}")


def fetch(url):
    return subprocess.check_output([
        "curl", "--fail", "--silent", "--show-error", "--location", "--proto", "=https",
        "--proto-redir", "=https", "--max-time", "60", "--max-filesize", "1048576", url,
    ])


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--refresh", action="store_true", help="download and verify before replacing files")
    parser.add_argument("ids", nargs="*", help="asset IDs (default: all)")
    args = parser.parse_args()
    registry = json.loads((ASSETS / "keys.json").read_text())
    keys = {key["id"]: key for key in registry if "url" in key}
    directory = ASSETS / "keys"
    if {p.stem for p in directory.glob("*.asc")} - keys.keys():
        parser.error("unregistered certificate in assets/keys")
    if unknown := set(args.ids) - keys.keys():
        parser.error(f"unknown certificate IDs: {sorted(unknown)}")
    updates = {}
    with tempfile.TemporaryDirectory() as home:
        for name in args.ids or keys:
            path = directory / (name + ".asc")
            key = keys[name]
            try:
                data = fetch(key["url"]) if args.refresh else path.read_bytes()
                data = b"\n".join(line.rstrip() for line in data.strip().splitlines()) + b"\n"
                verify(key, data, home)
            except (ValueError, OSError, subprocess.CalledProcessError) as error:
                parser.exit(1, f"{name}: {error}\n")
            if args.refresh and (not path.exists() or path.read_bytes() != data):
                updates[path] = data
    for path, data in updates.items():
        with tempfile.NamedTemporaryFile(dir=directory, delete=False) as staging:
            staging.write(data)
        staged = Path(staging.name)
        staged.chmod(0o644)
        staged.replace(path)
    print(f"Verified {len(args.ids or keys)} certificates, updated {len(updates)}")


if __name__ == "__main__":
    main()
