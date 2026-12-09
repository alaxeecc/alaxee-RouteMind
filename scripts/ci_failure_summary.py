"""Emit bounded GitHub annotations for failed CI tests from pytest JUnit XML."""
import sys
import xml.etree.ElementTree as ET
from pathlib import Path


def escape(value: str) -> str:
    return value.replace('%', '%25').replace('\r', '%0D').replace('\n', '%0A')


def main(path: Path) -> int:
    try:
        root = ET.parse(path).getroot()
    except (ET.ParseError, OSError):
        print('::error::Pytest failed; JUnit report unavailable or invalid.')
        return 0
    failed = 0
    for case in root.iter('testcase'):
        failure = case.find('failure')
        if failure is None:
            failure = case.find('error')
        if failure is None:
            continue
        failed += 1
        name = f"{case.get('classname', '')}::{case.get('name', '')}"[:300]
        detail = failure.get('message', 'See CI log for details.')[:1200]
        trace = (failure.text or '')[-3500:]
        print(f'::error::{escape(name)}: {escape(detail)}%0A{escape(trace)}')
        if failed >= 10:
            break
    if not failed:
        print('::error::Pytest failed without an individual test failure; see CI log.')
    return 0


if __name__ == '__main__':
    raise SystemExit(main(Path(sys.argv[1])))
