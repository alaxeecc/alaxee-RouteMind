"""Exercise the panel against only the fixture pipe, PID and temporary data dir."""
from pathlib import Path
import sys

import ai_pools
import desktop
import diagnosis
import routemind

pipe = routemind.Pipe(sys.argv[1])
assert diagnosis.core_pid(pipe) == int(sys.argv[2])
ports = diagnosis.core_listeners(pipe, desktop.MAGPIE_PORTS.values())
assert ports == {47898, 47899}, ports
proxies = pipe.get('/proxies')['proxies']
assert desktop.override_version(proxies) == desktop.OVERRIDE_REVISION, 'Smart did not expose the current override marker to the panel'
inventory = routemind.inventory(proxies, pipe.get('/providers/proxies')['providers'])
state, directory = sys.argv[3], Path(sys.argv[4])
for service in desktop.MAGPIE_PORTS:
    group = 'RM-Magpie-' + service
    ai_pools.attach(proxies, group, inventory, directory)
    if state == 'configure':
        eligible = proxies[group]['_eligible']
        assert group + '-v4' in proxies
        assert all(proxies[group + suffix]['hidden'] for suffix in ('-检测', '-检测2', '-检测3', '-检测4'))
        assert set(eligible) == {'primary', 'backup', 'openai'}
        assert eligible['backup']['provider'] == 'fixture'
        path = directory / (group + '.json')
        assert not path.exists()
        if service == 'Claude':
            ai_pools.save_target(path, 'https://example.com')
        continue
    message, ready = desktop.magpie_status(proxies, service, ports, lambda _: 'hidden')
    assert ready == (state != 'reject'), message
    if ready:
        mode = '已固定' if state == 'fixed' and service == 'Claude' else '智能优选'
        assert mode in message and 'hidden' in message, message
        expected = {'primary', 'backup'} if service == 'Claude' else {'primary', 'backup', 'openai'}
        assert proxies[group]['_pool'] == expected, (message, proxies[group]['_regions'])
        if mode == '智能优选':
            assert 'HTTPS 可达' in message, message
