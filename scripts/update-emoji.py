"""Build the picker catalog from Unicode emoji-test.txt and CLDR annotation XML."""
import argparse
import json
from pathlib import Path
import xml.etree.ElementTree as ET


def annotations(paths):
    translations = {}
    for path in paths:
        for entry in ET.parse(path).iter("annotation"):
            text = (entry.text or "").strip()
            if not text or text == "↑↑↑" or entry.get("alt", ""):
                continue
            char = entry.attrib["cp"].replace("\ufe0f", "")
            names = translations.setdefault(char, ["", ""])
            if entry.get("type") == "tts":
                names[0] = text
            else:
                names[1] = text.replace(" | ", " ")
    return translations


def catalog(path, translations):
    groups = {}
    version = ""
    for line in path.read_text(encoding="utf-8").splitlines():
        if line.startswith("# Version: "):
            version = line.removeprefix("# Version: ")
        if line.startswith("# group: "):
            group = groups.setdefault(line.removeprefix("# group: "), [])
        code, separator, label = line.partition("#")
        if not separator or not code.strip():
            continue
        scalars, status = (part.strip() for part in code.split(";"))
        if status not in {"fully-qualified", "component"}:
            continue
        emoji = "".join(chr(int(value, 16)) for value in scalars.split())
        name = label.strip().split(maxsplit=2)[2]
        localized, keywords = translations.get(emoji.replace("\ufe0f", ""), ("", ""))
        group.append([emoji, name, localized, keywords])
    if not version or not groups:
        raise ValueError("the Unicode input has no version or groups")
    return {"version": version, "groups": groups}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("emoji_test", type=Path)
    parser.add_argument("cldr_annotations", nargs="+", type=Path)
    parser.add_argument("-o", type=Path, default=Path("internal/web/static/emoji-data.json"))
    args = parser.parse_args()
    data = catalog(args.emoji_test, annotations(args.cldr_annotations))
    args.o.write_text(json.dumps(data, ensure_ascii=False, separators=(",", ":"))+"\n", encoding="utf-8")
    print(f"Unicode {data['version']}: {sum(map(len, data['groups'].values()))} emoji")
