"""Render untrusted controller strings without terminal control sequences."""
import unicodedata


def safe_terminal_text(value: str) -> str:
    """Escape controls, formatting controls and line separators, preserving ordinary text.

    This is a display representation, not a reversible or shell-escaped node name.
    """
    output = []
    for char in value:
        category = unicodedata.category(char)
        if char == '\\':
            output.append('\\\\')
        elif category in ('Cc', 'Cf', 'Cs', 'Zl', 'Zp'):
            codepoint = ord(char)
            output.append(f'\\u{codepoint:04x}' if codepoint <= 0xffff else f'\\U{codepoint:08x}')
        else:
            output.append(char)
    return ''.join(output)
