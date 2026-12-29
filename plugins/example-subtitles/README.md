# example.subtitles

The reference first-party plug-in. It is a subtitle provider for a synthetic
site (`api.subtitles.example.test`). It shows the patterns real providers
use:

- credentials delivered at `bonny_configure`;
- `http_do` through the host;
- host-side `html_select` and `regex_match`, which keep hot loops out of the
  guest (D27);
- `kv` caching.

It uses no real service and no real data.

```sh
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .
```

## Conformance kit (PLT-153)

`conformance/kit.json` lists cases. Each case gives the export, the input,
the HTTP exchanges in order (the request the plug-in must send and the
recorded response), and either the expected JSON output or the expected
error. `internal/platform/plugins/conformance` builds this module and replays the
kit. The replay fails on an unexpected request, a missing request, an output
that differs from the expected one, or a request to a host outside the
manifest's allow-list. CI runs it as part of `go test ./...`.

To add a case, record the upstream response into `conformance/fixtures/`.
Use synthetic data only. Then add the exchange and the expected output to
`kit.json`.
