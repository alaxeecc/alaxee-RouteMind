import subprocess
import sys
from pathlib import Path


def test_failure_summary_escapes_annotations_and_handles_missing_report(tmp_path):
    script = Path(__file__).resolve().parents[1] / 'scripts' / 'ci_failure_summary.py'
    report = tmp_path / 'result.xml'
    report.write_text('''<testsuites><testsuite>
      <testcase classname="tests.a" name="test_one"><failure message="bad%20&#10;thing"/></testcase>
      <testcase classname="tests.a" name="test_ok"/>
      <testcase classname="tests.a" name="test_error"><error message="oops"/></testcase>
      </testsuite></testsuites>''', encoding='utf-8')
    output = subprocess.check_output([sys.executable, str(script), str(report)], text=True)
    assert 'tests.a::test_one: bad%2520%0Athing' in output
    assert 'tests.a::test_error: oops' in output
    assert 'test_ok' not in output
    missing = subprocess.check_output([sys.executable, str(script), str(tmp_path / 'missing')], text=True)
    assert 'unavailable or invalid' in missing
