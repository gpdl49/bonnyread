# Bundled breached-password list

`breached.bin` is derived from a SecLists word list and ships in every build
(IAM-022). It holds no plaintext: each entry is the first 8 bytes of the
SHA-1 of a listed password, as a sorted big-endian uint64 table.
`scripts/fetch-breached-passwords` rebuilds it with `gen/`; the generator
stops unless the download matches the source SHA-256 below.

| Item | Value |
| --- | --- |
| Source | SecLists, `Passwords/Common-Credentials/xato-net-10-million-passwords-1000000.txt` |
| Repository | https://github.com/danielmiessler/SecLists |
| Pin | `fb7510824dd6a711b52efc1c92de145e4796731c` (`master`, 2026-12-15) |
| Source SHA-256 | `424a3e03a17df0a2bc2b3ca749d81b04e79d59cb7aeec8876a5a3f308d0caf51` (1,000,000 lines) |
| Selection | Entries of 12 to 1024 bytes (shorter ones already fail the length rule): 46,296 entries |
| `breached.bin` SHA-256 | `792219908384ec627fef9bda507dfdbe799b6429bfdbe7719de57de024614a5a` (370,368 bytes) |
| Licence | MIT, SecLists `LICENSE` at the pin (copyright 2018 Daniel Miessler), reproduced below. MIT is compatible with AGPL-3.0 distribution. |
| Upstream data | SecLists' `Passwords/Common-Credentials/README.md` names the origin as Mark Burnett's "Ten Million Passwords" release (xato.net, February 2015), the 1,000,000 most common of its 5,189,454 unique passwords. Burnett's release statement was not retrieved while preparing this bundle, so the status of the underlying data rests on the SecLists licence alone. |

This record states what was observed and is not a legal conclusion. RDM-020
reviews bundled third-party data before release.

## SecLists licence (at the pin)

```text
MIT License

Copyright (c) 2018 Daniel Miessler

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
