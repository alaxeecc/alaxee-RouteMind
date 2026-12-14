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
inventory = routemind.inventory(proxies, pipe.get('/providers/proxies')['providers'])
state, directory = sys.argv[3], Path(sys.argv[4])
for service in desktop.MAGPIE_PORTS:
    group = 'RM-Magpie-' + service
    ai_pools.attach(proxies, group, inventory, directory)
    if state == 'configure':
        eligible = proxies[group]['_eligible']
        if service == 'Claude':
            assert eligible['backup']['provider'] == 'fixture'
            ai_pools.save(directory / (group + '.json'), [eligible['primary'], eligible['backup']], 'https://example.com')
        else:
            ai_pools.save(directory / (group + '.json'), [eligible['openai']], '')
        continue
    message, ready = desktop.magpie_status(proxies, service, ports, lambda _: 'hidden')
    assert ready == (state != 'reject'), message
    if ready:
        mode = '已固定' if state == 'fixed' and service == 'Claude' else '智能优选'
        assert mode in message and 'hidden' in message, message
