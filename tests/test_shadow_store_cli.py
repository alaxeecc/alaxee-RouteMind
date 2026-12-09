import sys
import time
from contextlib import nullcontext
from unittest.mock import Mock

from routemind import cli
from routemind.policy.shadow import run_shadow
from routemind.store.shadow import read_shadow


def test_shadow_save_is_explicit_and_review_does_not_probe(monkeypatch, capsys, tmp_path):
    path = tmp_path / 'evidence.db'
    client = Mock()
    client.proxies.return_value = {
        'secret-group': {'type': 'Selector', 'all': ['secret-a', 'secret-b'], 'now': 'secret-a'},
        'secret-a': {'type': 'Vless'}, 'secret-b': {'type': 'Trojan'},
    }
    client.delay.return_value = 100
    result = run_shadow(client, 'secret-group', 'gstatic-http', gate=Mock(), wait=lambda _: None,
                        choose=lambda seq: seq[0], wall_clock=time.time)
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, '_shadow_client', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'ActivityGate', lambda _: Mock())
    monkeypatch.setattr(cli, 'run_shadow', lambda *a, **kw: result)
    monkeypatch.setattr(cli, 'default_shadow_path', lambda: path)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'shadow', 'secret-group'])
    assert cli.main() == 0
    assert not path.exists()
    assert '不保存' in capsys.readouterr().out
    monkeypatch.setattr(sys, 'argv', ['routemind', 'shadow', 'secret-group', '--save'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '已将本次成对实验伪名化保存' in output and 'secret' not in output
    assert len(read_shadow(path, 'secret-group')) == 1
    client.reset_mock()
    monkeypatch.setattr(sys, 'argv', ['routemind', 'shadow-history', 'secret-group'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '1 批' in output and 'secret' not in output
    client.proxies.assert_not_called()
    client.delay.assert_not_called()
    monkeypatch.setattr(sys, 'argv', ['routemind', 'clear-shadow'])
    assert cli.main() == 1
    assert len(read_shadow(path, 'secret-group')) == 1
    monkeypatch.setattr(sys, 'argv', ['routemind', 'clear-shadow', '--confirm'])
    assert cli.main() == 0
    assert read_shadow(path, 'secret-group') == ()


def test_watch_cli_is_foreground_read_only_and_never_prints_names(monkeypatch, capsys):
    from routemind.policy.shadow_watch import WatchSummary

    probe = Mock()
    monkeypatch.setattr(cli, '_shadow_client', lambda: probe)

    def watch(client, group, target, *, report, multi_target):
        assert client is probe and group == 'private-group' and target == 'gstatic-http'
        assert multi_target is False
        for i in range(1, 4):
            report(i, 'B')
        return WatchSummary(('B', 'B', 'B'))

    monkeypatch.setattr(cli, 'run_watch', watch)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'shadow-watch', 'private-group'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '第 3/3 批' in output and '未保存、未切换' in output
    assert 'private' not in output


def test_watch_multi_target_is_explicit_and_target_option_is_exclusive(monkeypatch, capsys):
    from routemind.policy.shadow_watch import MULTI_TARGETS, WatchSummary

    monkeypatch.setattr(cli, '_shadow_client', lambda: Mock())

    def watch(client, group, target, *, report, multi_target):
        assert multi_target is True
        report(1, 'B')
        return WatchSummary(('B', 'B', 'B'), MULTI_TARGETS)

    monkeypatch.setattr(cli, 'run_watch', watch)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'shadow-watch', 'private-group', '--multi-target'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '各只测一批' in output and '并非独立来源' in output and 'private' not in output
    monkeypatch.setattr(sys, 'argv', ['routemind', 'shadow-watch', 'private-group', '--multi-target',
                                     '--target', 'gstatic-http'])
    import pytest
    with pytest.raises(SystemExit) as exc:
        cli.main()
    assert exc.value.code == 2
