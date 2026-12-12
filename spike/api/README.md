# Bonnyread API qualification spike

For API-052 and OPN-027, **oapi-codegen v2.9.0 qualifies for the three local fixtures**. OpenAPI 3.1.0 generates strict `net/http` server bindings, a Go client, and TypeScript types from one document. The Go build and tests use runtime v1.10.0, nethttp-middleware v1.3.1, and kin-openapi v0.153.0. Startup validates the embedded document, and middleware validates incoming requests before strict dispatch. The response visitor writes and flushes SSE frames and uses the request context to exit on disconnect.

| Endpoint | Qualification |
| --- | --- |
| `GET /api/v1/meta` | Generated strict JSON response and typed clients |
| `POST /api/v1/searches` | Generated request and 202 response, required header, strict object validation, and OpenAPI 3.1 `type: [string, 'null']` for the optional indexer |
| `GET /api/v1/events?topics=searches` | Generated strict query and resume-header binding, `text/event-stream` documentation, a discriminated `oneOf` payload, and a hand-written stream visitor |

The Go and TypeScript smoke paths use generated payload types. The Go client's raw `StreamEvents` returns a response body that can be read incrementally. Its generated `StreamEventsWithResponse` reads to EOF, so use the raw method for live streams. The TypeScript smoke uses `openapi-fetch` with `parseAs: "stream"` and decodes the SSE framing before reading the typed event payload. JSON parsing in that smoke is a fixture assertion.

The fixtures use a 16-event, process-local replay window and a single topic. POST publishes one fixture result immediately and validates the idempotency header syntax. Authentication, permission enforcement, durable idempotency, and shared replay storage are outside this qualification.

## Reproduce

Use Go 1.26.0 or newer and Node 22.18 or newer with npm. Generated sources and the npm lockfile are checked in.

```sh
cd spike/api
npm ci
go generate ./...
npm run generate
npm run check
go test -race -count=1 -v ./...
```

Run `go run .` in one terminal and `npm run smoke` in another. The default address is `127.0.0.1:7979`. Set `SPIKE_URL` to point the smoke at a different local listener.

## Centerpoint evidence

Read-only review of Homestacks at `afc22f4cee73d5a19347afbd3ba59b2946cf0cc3` found the `centerpoint-gateway` Gateway using the `kgateway` class. Flux points to the shared kgateway chart pinned to **v2.5.2**. The Gateway terminates TLS, redirects HTTP to HTTPS via an HTTPRoute, and uses a MetalLB service with `externalTrafficPolicy: Local`. GatewayParameters sets Envoy resources. The complete source tree at that revision contains no path named for Bonnyread, so no app-specific route was available to reproduce from source. [Centerpoint manifests](https://github.com/gpdl49/homestacks/tree/afc22f4cee73d5a19347afbd3ba59b2946cf0cc3/clusters/centerpoint/kgateway-system) · [Chart pin](https://github.com/gpdl49/homestacks/blob/afc22f4cee73d5a19347afbd3ba59b2946cf0cc3/apps/kgateway/01-helmchart.yaml) · [HelmRelease values](https://github.com/gpdl49/homestacks/blob/afc22f4cee73d5a19347afbd3ba59b2946cf0cc3/apps/kgateway/03-helmrelease.yaml)

The actual published data-plane image is `cr.kgateway.dev/kgateway-dev/envoy-wrapper:v2.5.2` based on the chart registry, tag, and deployer defaults. The test ran Envoy **1.39.6** (build `aacd0340210b536e99ec44ebe59ab9d16b259552`) extracted from that image's Linux ARM64 manifest `sha256:0ee11caf06f7e1443c20159a48661537615b9c58de1655078f85896c5b983b7b`. The binary came from the digest-verified layer `sha256:028db4384cccae6b978216c2a8657502b76b3e0217a33333ec460b1d19e7019f` at `/usr/local/bin/envoy`. [Chart defaults](https://github.com/kgateway-dev/kgateway/blob/v2.5.2/install/helm/kgateway/values.yaml) · [Deployer defaults](https://github.com/kgateway-dev/kgateway/blob/v2.5.2/pkg/deployer/gateway_parameters.go)

| Evidence | Result |
| --- | --- |
| Direct loopback HTTP/1.1 | 13 invalid input cases return a problem response, and invalid POSTs leave the event log empty. SSE delivers the initial retry hint, live frames, a heartbeat, ordered replay, a subsequent live event, and reset for expired or future cursors. Cancellation releases the upstream handler within two seconds. |
| Published Envoy binary on loopback | The same SSE assertions pass over TLS and downstream HTTP/2 with an HTTP/1.1 Go backend. The fixture uses an exact SSE route with `timeout: 0s` and the router filter. The 15-second heartbeat arrives on the open stream. The retry hint and live/replayed event reads each have a two-second threshold, as does release after cancellation. |
| Centerpoint's reconciled stack | Manifest and upstream source evidence only. The local host had no container runtime or local Kubernetes tooling for controller/xDS testing. Centerpoint's generated routes, policies, TLS and MetalLB path remain unverified. |

For the binary test, extract `/usr/local/bin/envoy` from the published wrapper image for your architecture, then run `SPIKE_ENVOY=/absolute/path/to/envoy go test -race -count=1 -run TestSSEThroughEnvoy -v`. The test starts and stops Envoy on ephemeral loopback ports with [the static fixture](envoy.yaml). The stream route's explicit zero timeout matters because the default route timeout is 15 seconds. The pinned translator maps an HTTPRoute request timeout into Envoy's route action. A future route test should use the reconciled SSE rule to verify the effective timeout and filters. [kgateway request timeouts](https://kgateway.dev/docs/envoy/latest/resiliency/timeouts/request/) · [Pinned translator](https://github.com/kgateway-dev/kgateway/blob/v2.5.2/pkg/krtcollections/builtin.go)
