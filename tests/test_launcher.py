from routemind import desktop_launcher
from routemind.desktop.app import GuiError


def test_launcher_success(monkeypatch):
    monkeypatch.setattr(desktop_launcher, 'launch', lambda: 0)
    assert desktop_launcher.main() == 0


def test_launcher_expected_gui_error(monkeypatch):
    errors = []
    def fail():
        raise GuiError('无法打开界面')
    monkeypatch.setattr(desktop_launcher, 'launch', fail)
    monkeypatch.setattr(desktop_launcher, '_show_error', errors.append)
    assert desktop_launcher.main() == 1
    assert errors == ['无法打开界面']


def test_launcher_unexpected_error_does_not_expose_detail(monkeypatch):
    errors = []
    def fail():
        raise RuntimeError('private details')
    monkeypatch.setattr(desktop_launcher, 'launch', fail)
    monkeypatch.setattr(desktop_launcher, '_show_error', errors.append)
    assert desktop_launcher.main() == 1
    assert 'private details' not in errors[0]
