# Embedded movie ID fixture

The clip is a lossless remux of Bonnyread's generated Lantern Harbor clip.
FFmpeg's `use_metadata_tags` mode writes the synthetic `tmdb_id` and
`imdb_id` as QuickTime `mdta` entries. The scanner reads the
[movie metadata key table and item list](https://developer.apple.com/documentation/quicktime-file-format/metadata_atoms_and_types).
