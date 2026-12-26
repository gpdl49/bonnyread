# Archive fixtures

Synthetic archives written byte by byte for these tests; no third-party
content. Each holds `a.txt` (`hello`), the directory `dir` and `dir/b.srt`
(a one-cue subtitle).

- `rar5.rar`, `rar4.rar`: RAR 5 and RAR 4, stored entries.
- `stored.7z`: 7z with the copy coder and a plain header.
- `lzma2.7z`: 7z with LZMA2 entries and a compressed header.
- `encrypted.rar`, `encrypted.7z`: marked as encrypted; their content is not
  real ciphertext, because the host refuses them before decrypting.
