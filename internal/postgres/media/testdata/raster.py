"""Synthetic PDF fixture only. Production needs an isolated renderer."""
import sys

import pypdfium2


document = pypdfium2.PdfDocument(sys.stdin.buffer.read(16 << 20))
if len(document) != 1:
    raise ValueError("fixture expects one page")
page = document[0]
if page.get_width() > 400 or page.get_height() > 400:
    raise ValueError("fixture page is too large")
page.render(scale=1).to_pil().save(sys.stdout.buffer, format="PNG")
