import { strict as assert } from "node:assert";
import createClient from "openapi-fetch";
import type { components, paths } from "./api.gen.js";

const baseUrl = process.env.SPIKE_URL ?? "http://127.0.0.1:7979";
const client = createClient<paths>({ baseUrl });
const signal = AbortSignal.timeout(5_000);
const meta = await client.GET("/api/v1/meta", { signal });
assert.equal(meta.data?.apiVersion, "0.1.0");

const search = await client.POST("/api/v1/searches", {
  signal,
  params: { header: { "Idempotency-Key": "typescript-smoke" } },
  body: { query: "Earthsea", indexerId: null },
});
assert.equal(search.response.status, 202);
assert.ok(search.data?.searchId);

const searchID = Number(search.data.searchId);
const stream = await client.GET("/api/v1/events", {
  signal,
  params: { query: { topics: "searches" }, header: { "Last-Event-ID": searchID - 1 } },
  parseAs: "stream",
});
assert.match(stream.response.headers.get("content-type") ?? "", /^text\/event-stream/);
assert.ok(stream.data);
const reader = stream.data.getReader();
try {
  const decoder = new TextDecoder();
  let pending = "";
  for (;;) {
    const { value, done } = await reader.read();
    assert.ok(!done, "stream closed before the replayed event");
    pending += decoder.decode(value, { stream: true });
    const frames = pending.split("\n\n");
    pending = frames.pop() ?? "";
    const frame = frames.find((part) => part.startsWith("id: "));
    if (!frame) continue;
    const data = frame.split("\n").find((line) => line.startsWith("data: "));
    assert.ok(data);
    const event: components["schemas"]["Event"] = JSON.parse(data.slice(6));
    assert.equal(event.type, "search.indexer_completed");
    assert.equal(event.searchId, search.data.searchId);
    console.log("Typed meta, search and SSE replay passed");
    break;
  }
} finally {
  await reader.cancel();
}
