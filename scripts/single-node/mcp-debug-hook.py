#!/usr/bin/env python3
"""Generate but do not install the opt-in hook for this workstation controller."""
from hashlib import sha256
from pathlib import Path
import argparse
import os

BASE = "eebe9a716265f9b5027eb2745411d2d5849099b1582ba091e8e963f93cc2022d"
BEFORE = """ start) start ;;
 stop) stop ;;
 restart) stop; start ;;"""
AFTER = """ start) start; ../mcp-debug/control start ;;
 stop) ../mcp-debug/control stop; stop ;;
 restart) ../mcp-debug/control stop; stop; start; ../mcp-debug/control start ;;"""


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("controller", type=Path)
    parser.add_argument("new_file", type=Path)
    args = parser.parse_args()
    source = args.controller.read_bytes()
    if sha256(source).hexdigest() != BASE or source.count(BEFORE.encode()) != 1:
        raise SystemExit("Unexpected HTTPS controller. No change made.")
    with args.new_file.open("xb") as out:
        os.fchmod(out.fileno(), 0o700)
        out.write(source.replace(BEFORE.encode(), AFTER.encode()))


if __name__ == "__main__":
    main()
