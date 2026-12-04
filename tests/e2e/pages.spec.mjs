import { test, expect } from "@playwright/test";
import { start } from "./host.mjs";

let srv;
test.beforeAll(async () => { srv = await start(); });
test.afterAll(() => srv.server.close());

const PLUGIN = "io.cwrau.wakeup";
const entry = (id, payload) => ({ plugin_id: PLUGIN, slot: "page", id, payload });

const approval = (id, message) => ({
  id, requester: "req", target: "tgt", op: "add", message,
  summary: "Wakeup for tgt: " + message.slice(0, 20), requestedAt: "2026-10-29T12:00:00Z", expiresAt: "2026-10-30T12:00:00Z",
  facts: [{ key: "action", value: "schedule a wakeup" }, { key: "target session", value: "tgt" }],
});

const approvalsState = (extra = {}) => ({ version: 1, now: "2026-10-29T12:00:00Z", pending: [approval("aaaa1111", "do <img src=x onerror=window.__pwned=1> now")], more: 0, history: [], ...extra });

const combined = (approvals, wakeups) => [entry("wakeups", { version: 2, approvals, wakeups })];
const noWakeups = { version: 1, now: "2026-10-29T12:00:00Z", items: [], more: 0 };
const openA = (page, approvals) => open(page, combined(approvals, noWakeups));
const openW = (page, wakeups) => open(page, combined(approvalsState({ pending: [] }), wakeups));

async function open(page, entries, sessions = { sessions: [] }) {
  await page.goto(srv.base + "/shell?page=wakeups");
  await page.evaluate((s) => { window.__sessions = s; }, sessions);
  await page.evaluate((e) => window.__setState(e), entries);
  return page.frameLocator("#f");
}

test("approvals: message is shown verbatim as inert text", async ({ page }) => {
  const f = await openA(page, approvalsState());
  await expect(f.locator("pre.message")).toHaveText("do <img src=x onerror=window.__pwned=1> now");
  await expect(f.locator("pre.message img")).toHaveCount(0);
  expect(await page.evaluate(() => window.__pwned)).toBeUndefined();
});

test("approvals: approve needs a second deliberate click and sends confirmed", async ({ page }) => {
  const f = await openA(page, approvalsState());
  await f.getByRole("button", { name: "Approve…" }).click();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  await f.getByRole("button", { name: "Confirm approve" }).click();
  await expect.poll(() => page.evaluate(() => window.__actions)).toEqual([{ method: "approval.approve", params: { id: "aaaa1111", confirmed: true } }]);
});

test("approvals: cancelling the confirmation sends nothing", async ({ page }) => {
  const f = await openA(page, approvalsState());
  await f.getByRole("button", { name: "Approve…" }).click();
  await f.getByRole("button", { name: "Cancel" }).click();
  await expect(f.getByRole("button", { name: "Approve…" })).toBeVisible();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
});

test("approvals: deny sends the reason", async ({ page }) => {
  const f = await openA(page, approvalsState());
  await f.getByPlaceholder("reason (optional)").fill("not now");
  await f.getByRole("button", { name: "Deny" }).click();
  await expect.poll(() => page.evaluate(() => window.__actions)).toEqual([{ method: "approval.deny", params: { id: "aaaa1111", reason: "not now" } }]);
});

test("approvals: reads the {entries} shape too", async ({ page }) => {
  await page.goto(srv.base + "/shell?page=wakeups");
  await page.evaluate((e) => { window.__shape = "entries"; window.__setState(e); }, combined(approvalsState(), noWakeups));
  await expect(page.frameLocator("#f").locator("pre.message")).toBeVisible({ timeout: 5000 });
});

test("approvals: a refusal of a non-dashboard login is shown", async ({ page }) => {
  const refusal = { method: "approval.approve", origin: "token", at: "2026-10-29T12:00:05Z" };
  const f = await openA(page, approvalsState({ refusal }));
  const alert = f.getByRole("alert");
  await expect(alert).toContainText("token");
  await expect(alert).toContainText("approve");
  await expect(alert).toContainText("dashboard passphrase login");
});

test("approvals: a refusal drops the local confirm step", async ({ page }) => {
  const f = await openA(page, approvalsState());
  await f.getByRole("button", { name: "Approve…" }).click();
  await expect(f.getByRole("button", { name: "Confirm approve" })).toBeVisible();
  const refusal = { method: "approval.approve", origin: "token", at: "2026-10-29T12:00:05Z" };
  await page.evaluate((e) => window.__setState(e), combined(approvalsState({ refusal }), noWakeups));
  await expect(f.getByRole("alert")).toBeVisible({ timeout: 5000 });
  await expect(f.getByRole("button", { name: "Confirm approve" })).toHaveCount(0);
  await expect(f.getByRole("button", { name: "Approve…" })).toBeVisible();
});

test("approvals: no refusal banner without a refusal", async ({ page }) => {
  const f = await openA(page, approvalsState());
  await expect(f.locator("pre.message")).toBeVisible();
  await expect(f.getByRole("alert")).toHaveCount(0);
});

test("approvals: typed reason survives a state refresh that changed nothing", async ({ page }) => {
  const f = await openA(page, approvalsState());
  const input = f.getByPlaceholder("reason (optional)");
  await input.fill("typing");
  await page.evaluate(() => window.__setState([{ plugin_id: "io.cwrau.wakeup", slot: "page", id: "wakeups", payload: { ...window.__state[0].payload, now: "2026-10-29T12:00:09Z" } }]));
  await page.waitForTimeout(2500);
  await expect(input).toHaveValue("typing");
});

test("approvals: deep link focuses the card", async ({ page }) => {
  const f = await openA(page, approvalsState());
  await expect(f.locator("pre.message")).toBeVisible();
  await page.evaluate(() => window.__context({ link: "aaaa1111" }));
  await expect(f.locator(".card")).toHaveCSS("outline-style", "solid");
});

const wakeupsState = () => ({
  version: 1, now: "2026-10-29T12:00:00Z", more: 0,
  items: [{ id: "20261029-100000-abcd", session: "s1", title: "Alpha", kind: "recurring", spec: "Mon 09:00", next: "2026-11-02T09:00:00Z", conditions: ["work.target"], limits: ["weekly>90"], deferredSince: "2026-10-29T08:00:00Z", runs: 3, lastFired: "", message: "<b>bold?</b>", cut: false }],
});

test("wakeups: item rendered as inert text with conditions", async ({ page }) => {
  const f = await openW(page, wakeupsState());
  await expect(f.getByText("<b>bold?</b>")).toBeVisible();
  await expect(f.locator("b")).toHaveCount(0);
  await expect(f.getByText("work.target")).toBeVisible();
  await expect(f.getByText("Alpha")).toBeVisible();
});

test("wakeups: cancel needs confirmation and sends the id", async ({ page }) => {
  const f = await openW(page, wakeupsState());
  await f.getByRole("button", { name: "Cancel wakeup…" }).click();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  await f.getByRole("button", { name: "Confirm cancel" }).click();
  await expect.poll(() => page.evaluate(() => window.__actions)).toEqual([{ method: "wakeup.cancel", params: { id: "20261029-100000-abcd" } }]);
});

test("wakeups: keep abandons the cancel", async ({ page }) => {
  const f = await openW(page, wakeupsState());
  await f.getByRole("button", { name: "Cancel wakeup…" }).click();
  await f.getByRole("button", { name: "Keep" }).click();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  await expect(f.getByRole("button", { name: "Cancel wakeup…" })).toBeVisible();
});

test("approvals: invisible and direction-changing characters are shown escaped", async ({ page }) => {
  const sneaky = "rm -rf ‮/ ten​x \u{e0041}";
  const state = approvalsState({ pending: [approval("bbbb2222", sneaky)] });
  const f = await openA(page, state);
  const text = await f.locator("pre.message").textContent();
  expect(text).toBe("rm -rf ⟦U+202E⟧/ ten⟦U+200B⟧x ⟦U+E0041⟧");
  const raw = await f.locator(".card").innerHTML();
  expect(raw).not.toContain("‮");
  expect(raw).not.toContain("​");
  expect(raw).not.toContain("\u{e0041}");
});

test("approvals: hidden characters in a requester or fact are escaped too", async ({ page }) => {
  const item = approval("cccc3333", "plain");
  item.facts = [{ key: "target session", value: "victim‮" }];
  item.summary = "Wakeup​ for x";
  const f = await openA(page, approvalsState({ pending: [item] }));
  const card = await f.locator(".card").innerText();
  expect(card).toContain("victim⟦U+202E⟧");
  expect(card).toContain("Wakeup⟦U+200B⟧ for x");
});

test("approvals: an edit shows the message that will run and the one it replaces", async ({ page }) => {
  const item = approval("dddd4444", "new text");
  item.current = "old text";
  const f = await openA(page, approvalsState({ pending: [item] }));
  await expect(f.locator("pre.message")).toHaveText("new text");
  await expect(f.locator("pre.current")).toHaveText("old text");
});

test("wakeups: hidden characters in a message are shown escaped", async ({ page }) => {
  const state = wakeupsState();
  state.items[0].message = "a‮b\u{e0041}c";
  const f = await openW(page, state);
  await expect(f.getByText("a⟦U+202E⟧b⟦U+E0041⟧c")).toBeVisible();
});

test("approvals: emoji selector is kept after a symbol but invisible selectors are escaped", async ({ page }) => {
  const msg = "ok ❤️ 1️⃣ bad x️ y᠋ z឴ w︀";
  const f = await openA(page, approvalsState({ pending: [approval("eeee5555", msg)] }));
  await expect(f.locator("pre.message")).toHaveText("ok ❤️ 1️⃣ bad x⟦U+FE0F⟧ y⟦U+180B⟧ z⟦U+17B4⟧ w⟦U+FE00⟧");
});

const bigWakeups = (n) => {
  const s = wakeupsState();
  s.items = Array.from({ length: n }, (_, i) => ({ ...s.items[0], id: "20261029-100000-" + String(i).padStart(4, "0"), message: "wakeup " + i }));
  return s;
};

test("one page: approvals come first, then wakeups, then decisions", async ({ page }) => {
  const approvals = approvalsState({ history: [{ id: "h1", requester: "r", target: "t", summary: "old decision", outcome: "approved", reason: "", at: "2026-10-29T11:00:00Z" }] });
  const f = await open(page, combined(approvals, bigWakeups(3)));
  await expect(f.locator("h2")).toHaveText(["Waiting for approval", "Pending wakeups", "Recent decisions"]);
  const top = (loc) => loc.evaluate((e) => e.getBoundingClientRect().top);
  expect(await top(f.getByRole("button", { name: "Approve…" }))).toBeLessThan(await top(f.getByText("wakeup 0")));
  expect(await top(f.getByText("wakeup 2"))).toBeLessThan(await top(f.getByText("old decision")));
});

test("one page: a long wakeup list never moves the approval buttons", async ({ page }) => {
  const f = await open(page, combined(approvalsState(), bigWakeups(40)));
  const button = f.getByRole("button", { name: "Approve…" });
  await expect(button).toBeInViewport();
  await expect(f.getByText("wakeup 39")).toHaveCount(1);
});

test("one page: approving and cancelling work side by side", async ({ page }) => {
  const f = await open(page, combined(approvalsState(), bigWakeups(2)));
  await f.getByRole("button", { name: "Approve…" }).click();
  await f.getByRole("button", { name: "Cancel wakeup…" }).first().click();
  await f.getByRole("button", { name: "Confirm cancel" }).click();
  await f.getByRole("button", { name: "Confirm approve" }).click();
  await expect.poll(() => page.evaluate(() => window.__actions)).toEqual([
    { method: "wakeup.cancel", params: { id: "20261029-100000-0000" } },
    { method: "approval.approve", params: { id: "aaaa1111", confirmed: true } },
  ]);
});

test("one page: a missing wakeup section says so and keeps the approvals usable", async ({ page }) => {
  const f = await open(page, combined(approvalsState(), undefined));
  await expect(f.getByText("No data yet.")).toBeVisible();
  await expect(f.getByRole("button", { name: "Approve…" })).toBeVisible();
});

test("one page: a truncated wakeup list is announced and approvals stay", async ({ page }) => {
  const f = await open(page, [entry("wakeups", { version: 2, approvals: approvalsState(), truncated: "wakeups" })]);
  await expect(f.getByText("does not fit next to the approvals")).toBeVisible();
  await expect(f.getByRole("button", { name: "Approve…" })).toBeVisible();
});

const live = { sessions: [{ id: "req", title: "Requester" }, { id: "tgt", title: "Target" }, { id: "gone", title: "Old", trashed: true }, { id: "bad id", title: "Spaces" }] };

const linked = (id, extra = {}) => {
  const item = approval(id, "see /session/tgt and [x](/session/req)");
  item.facts = [
    { key: "requested by", value: "req", session: "req" },
    { key: "target session", value: "tgt", session: "tgt" },
    { key: "action", value: "schedule a wakeup" },
  ];
  return { ...item, ...extra };
};

test("sessions: requester and target open their session through the bridge only", async ({ page }) => {
  const f = await open(page, combined(approvalsState({ pending: [linked("ffff6666")] }), noWakeups), live);
  const req = f.locator("a.session", { hasText: "req" });
  const tgt = f.locator("a.session", { hasText: "tgt" });
  await expect(req).toHaveAttribute("href", "#");
  await req.click();
  await tgt.click();
  await expect.poll(() => page.evaluate(() => window.__opened)).toEqual([{ id: "req" }, { id: "tgt" }]);
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  expect(page.url()).toContain("/shell?page=wakeups");
  await expect(f.getByRole("button", { name: "Approve…" })).toBeVisible();
});

test("sessions: trashed, unknown and malformed ids are plain text", async ({ page }) => {
  const item = linked("gggg7777");
  item.facts = [
    { key: "requested by", value: "gone", session: "gone" },
    { key: "target session", value: "nobody", session: "nobody" },
    { key: "new target session", value: "bad id", session: "bad id" },
    { key: "created by", value: "javascript:x", session: "javascript:x" },
  ];
  const f = await open(page, combined(approvalsState({ pending: [item] }), noWakeups), live);
  await expect(f.locator(".card .row .v").first()).toHaveText("gone");
  await expect(f.locator("a")).toHaveCount(0);
});

test("sessions: a link comes from the id field, never from titles or message text", async ({ page }) => {
  const item = linked("hhhh8888");
  item.facts = [{ key: "target session", value: "Requester", session: "" }];
  item.summary = "Wakeup for req: /session/req";
  const f = await open(page, combined(approvalsState({ pending: [item] }), noWakeups), live);
  await expect(f.locator("a")).toHaveCount(0);
});

test("sessions: a wakeup's session and the decision history link too", async ({ page }) => {
  const history = [{ id: "h1", requester: "req", requesterSession: "req", target: "gone", targetSession: "gone", summary: "old", outcome: "approved", reason: "", at: "2026-10-29T11:00:00Z" }];
  const f = await open(page, combined(approvalsState({ pending: [], history }), wakeupsState()), live);
  await expect(f.locator("a.session")).toHaveText(["req"]);
  await f.locator("a.session").click();
  await expect.poll(() => page.evaluate(() => window.__opened)).toEqual([{ id: "req" }]);
  const wk = wakeupsState();
  wk.items[0].session = "tgt";
  await page.evaluate((e) => window.__setState(e), combined(approvalsState({ pending: [] }), wk));
  await expect(f.locator("a.session", { hasText: "tgt" })).toBeVisible({ timeout: 5000 });
});

test("sessions: a session trashed after render stops opening on click", async ({ page }) => {
  const f = await open(page, combined(approvalsState({ pending: [linked("iiii9999")] }), noWakeups), live);
  const req = f.locator("a.session", { hasText: "req" });
  await expect(req).toBeVisible();
  await page.evaluate(() => { window.__sessions = { sessions: [{ id: "req", title: "Requester", trashed: true }] }; });
  await req.click();
  await expect(f.locator("a.session")).toHaveCount(0);
  expect(await page.evaluate(() => window.__opened)).toEqual([]);
});
