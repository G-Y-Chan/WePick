/* global __dirname */
const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { after, test } = require("node:test");
const ts = require("typescript");

// Exercise the real TypeScript modules with Node's test runner, without Expo
// or a separate test framework. TypeScript is already a dev dependency.
const compiledDir = fs.mkdtempSync(path.join(os.tmpdir(), "wepick-api-test-"));
after(() => fs.rmSync(compiledDir, { recursive: true, force: true }));
for (const name of ["client", "http"]) {
  const source = fs.readFileSync(
    path.join(__dirname, "../services/api", `${name}.ts`),
    "utf8",
  );
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: {
      module: ts.ModuleKind.CommonJS,
      target: ts.ScriptTarget.ES2022,
    },
  });
  fs.writeFileSync(path.join(compiledDir, `${name}.js`), outputText);
}

const { API_BASE_URL } = require(path.join(compiledDir, "client.js"));
const { getRoomCode, joinRoom, startRoom, getCardData } = require(
  path.join(compiledDir, "http.js"),
);

const filters = {
  latitude: 1.3521,
  longitude: 103.8198,
  radius: 8000,
  maxPrice: 2,
  category: "restaurant",
  openNow: true,
};

function respond(t, body, status = 200) {
  t.mock.method(console, "log", () => {});
  return t.mock.method(globalThis, "fetch", async () =>
    new Response(body, { status }),
  );
}

test("starting a room preserves the backend error instead of crashing on null.Body", async (t) => {
  const message = "failed to fetch places: Google Places API key is invalid";
  respond(t, JSON.stringify({ Header: "Start Room Error", Body: message }), 400);

  await assert.rejects(startRoom("000123", filters), { message });
});

test("starting a room sends filters and returns the successful status", async (t) => {
  const fetchMock = respond(t, JSON.stringify({ Header: "Start Status", Body: "True" }));

  assert.equal(await startRoom("000123", filters), "true");
  const [url, options] = fetchMock.mock.calls[0].arguments;
  assert.equal(url, `${API_BASE_URL}/rooms/000123/start`);
  assert.equal(options.method, "POST");
  assert.deepEqual(JSON.parse(options.body), { filters });
});

test("network failures reach the room-start caller unchanged", async (t) => {
  const failure = new TypeError("Failed to fetch");
  t.mock.method(console, "log", () => {});
  t.mock.method(globalThis, "fetch", async () => { throw failure; });

  await assert.rejects(startRoom("000123", filters), (error) => error === failure);
});

for (const [label, body] of [
  ["empty body", ""],
  ["whitespace body", "   "],
  ["JSON null", "null"],
  ["JSON array", "[]"],
  ["JSON string", '"ok"'],
  ["JSON boolean", "true"],
  ["JSON number", "42"],
  ["malformed JSON", '{"Body":'],
  ["HTML instead of JSON", "<html>Starting service...</html>"],
]) {
  test(`room start rejects ${label} without a property-access crash`, async (t) => {
    respond(t, body);

    await assert.rejects(startRoom("000123", filters), (error) => {
      assert.ok(error instanceof Error);
      assert.match(error.message, /response/i);
      assert.doesNotMatch(error.message, /null is not an object|Cannot read properties/);
      return true;
    });
  });
}

test("an error using Message is preserved", async (t) => {
  respond(t, JSON.stringify({ Message: "Service unavailable" }), 503);

  await assert.rejects(getRoomCode(), { message: "Service unavailable" });
});

test("plain-text HTTP errors are preserved", async (t) => {
  respond(t, "Upstream unavailable", 502);

  await assert.rejects(getRoomCode(), { message: "Upstream unavailable" });
});

for (const [label, body] of [
  ["empty", ""],
  ["null", "null"],
  ["HTML", "<html>Service unavailable</html>"],
  ["non-string error field", '{"Body":{"message":"unavailable"}}'],
]) {
  test(`${label} HTTP errors retain their status`, async (t) => {
    respond(t, body, 503);

    await assert.rejects(getRoomCode(), /503/);
  });
}

test("room creation returns the code with leading zeros", async (t) => {
  respond(t, JSON.stringify({ Header: "Room Code", Body: "000123" }));

  assert.equal(await getRoomCode(), "000123");
});

test("joining a room propagates its backend error", async (t) => {
  respond(t, JSON.stringify({ Body: "room already started" }), 403);

  await assert.rejects(joinRoom("000123"), { message: "room already started" });
});

test("joining a room returns the successful status", async (t) => {
  respond(t, JSON.stringify({ Header: "Join Status", Body: "True" }));

  assert.equal(await joinRoom("000123"), "true");
});

test("loading cards propagates its backend error", async (t) => {
  respond(t, JSON.stringify({ Body: "Failed to fetch cards: Redis unavailable" }), 500);

  await assert.rejects(getCardData("000123"), {
    message: "Failed to fetch cards: Redis unavailable",
  });
});

test("loading cards preserves the returned card array", async (t) => {
  const cards = [{ id: "place-123", title: "Nearby cafe" }];
  respond(t, JSON.stringify({ Header: "CARD_DATA", Cards: cards }));

  assert.deepEqual(await getCardData("000123"), cards);
});
