import test from "node:test";
import assert from "node:assert/strict";
import { secureCompare, verifySuperadminSecret, resetRateLimit } from "../lib/superadmin.js";
import { createConnection, verifyConnectionOtp, sendConnectionOtp, deleteConnection } from "../lib/connections.js";
import { GET as getMessagesRoute } from "../app/api/connections/[hash]/messages/route.js";

test("Integration & Concurrency: secureCompare handles edge case string lengths without length leaks or errors", () => {
  // Test empty vs non-empty
  assert.equal(secureCompare("", ""), true);
  assert.equal(secureCompare("", "admin"), false);
  assert.equal(secureCompare("admin", ""), false);

  // Test different lengths with same prefix
  assert.equal(secureCompare("admin", "admin123"), false);
  assert.equal(secureCompare("admin123", "admin"), false);

  // Test exact match
  assert.equal(secureCompare("correct_master_password_2026", "correct_master_password_2026"), true);

  // Test 1-byte difference
  assert.equal(secureCompare("correct_master_password_2026", "correct_master_password_2027"), false);

  // Test non-string types
  assert.equal(secureCompare(null, "admin"), false);
  assert.equal(secureCompare(undefined, "admin"), false);
  assert.equal(secureCompare(12345, "12345"), false);
  assert.equal(secureCompare({}, {}), false);

  // Test long strings (10,000 chars)
  const longA = "a".repeat(10000);
  const longB = "a".repeat(10000);
  const longC = "a".repeat(9999) + "b";
  assert.equal(secureCompare(longA, longB), true);
  assert.equal(secureCompare(longA, longC), false);
});

test("Concurrency: Parallel OTP verification handles simultaneous requests safely", async () => {
  const conn = await createConnection({ ownerPhone: "919999988888" });
  const hash = conn.hash;

  try {
    const otpRes = await sendConnectionOtp(hash);
    assert.equal(otpRes.success, true);
    const code = otpRes.devOtp;
    assert.ok(code, "devOtp must be available in non-production");

    // Fire 5 concurrent verification requests with the valid OTP
    const promises = Array.from({ length: 5 }, () => verifyConnectionOtp(hash, code));
    const results = await Promise.all(promises);

    // All should return valid: true (due to grace-period token caching) or at least 1 must succeed and return a valid token
    const validCount = results.filter((r) => r.valid === true).length;
    assert.ok(validCount >= 1, "At least one verification should succeed");
    
    // Tokens returned should all be identical
    const tokens = new Set(results.filter((r) => r.valid).map((r) => r.token));
    assert.equal(tokens.size, 1, "All concurrent valid verifications should return the exact same session token");
  } finally {
    await deleteConnection(hash);
  }
});

test("Concurrency & Security: Parallel incorrect OTP attempts trigger brute-force lockout", async () => {
  const conn = await createConnection({ ownerPhone: "919999977777" });
  const hash = conn.hash;

  try {
    await sendConnectionOtp(hash);

    // Attempt 10 concurrent invalid OTP guesses
    const badPromises = Array.from({ length: 10 }, (_, i) =>
      verifyConnectionOtp(hash, `99999${i}`)
    );
    const results = await Promise.all(badPromises);

    // All must be invalid
    results.forEach((r) => {
      assert.equal(r.valid, false);
    });

    // Verify that attempting to use the exhausted/deleted challenge fails
    const finalAttempt = await verifyConnectionOtp(hash, "999999");
    assert.equal(finalAttempt.valid, false);
    assert.match(finalAttempt.error, /No active verification code found|Too many incorrect attempts/i);
  } finally {
    await deleteConnection(hash);
  }
});

test("Integration: Messages route propagates chatJid and parameters to bridge request", async () => {
  const originalFetch = globalThis.fetch;
  let requestedUrl = null;

  globalThis.fetch = async (url, options) => {
    requestedUrl = url;
    return {
      ok: true,
      json: async () => ({
        messages: [
          {
            id: "msg_test_1",
            chatJid: "919876543210@s.whatsapp.net",
            sender: "919876543210@s.whatsapp.net",
            content: "Hello from bridge",
            timestamp: new Date().toISOString(),
            isFromMe: false,
            origin: "remote",
          },
        ],
      }),
    };
  };

  try {
    const req = new Request("http://localhost:3000/api/connections/TEST01/messages?limit=50&chatJid=919876543210%40s.whatsapp.net");
    const res = await getMessagesRoute(req, { params: Promise.resolve({ hash: "TEST01" }) });
    const data = await res.json();

    assert.ok(requestedUrl, "Fetch should have been called");
    assert.match(requestedUrl, /TEST01\/messages\?limit=50&chatJid=919876543210%40s\.whatsapp\.net/);
    assert.equal(data.messages.length, 1);
    assert.equal(data.messages[0].id, "msg_test_1");
  } finally {
    globalThis.fetch = originalFetch;
  }
});
