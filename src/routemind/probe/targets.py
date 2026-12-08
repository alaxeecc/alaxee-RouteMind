"""Built-in, fixed low-payload targets; not a user-supplied URL facility."""
from types import MappingProxyType

# Availability is not guaranteed; explicit selection is required for alternatives.
TARGETS = MappingProxyType({
    'gstatic-http': 'http://www.gstatic.com/generate_204',
    'gstatic-https': 'https://www.gstatic.com/generate_204',
    'cloudflare-https': 'https://cp.cloudflare.com/generate_204',
})
DEFAULT_TARGET = 'gstatic-http'

# The original HTTP identifier must remain stable for already-saved data.
TARGET_IDS = MappingProxyType({
    'gstatic-http': 'gstatic-204-http-v1',
    'gstatic-https': 'gstatic-204-https-v1',
    'cloudflare-https': 'cloudflare-204-https-v1',
})
