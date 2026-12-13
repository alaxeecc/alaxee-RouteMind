"""Check the panel against only the pipe and PID created by the integration test."""
import sys

import desktop
import diagnosis
import routemind

pipe = routemind.Pipe(sys.argv[1])
assert diagnosis.core_pid(pipe) == int(sys.argv[2])
ports = diagnosis.core_listeners(pipe, desktop.MAGPIE_PORTS.values())
assert ports == {47898, 47899}, ports
proxies = pipe.get('/proxies')['proxies']
for service in desktop.MAGPIE_PORTS:
    message, ready = desktop.magpie_status(proxies, service, ports, lambda _: 'hidden')
    assert ready == (sys.argv[3] != 'reject'), message
    if ready:
        slot = sys.argv[3] if service == 'Claude' else '主'
        assert f'RM-Magpie-{service}-{slot}' in message, message
