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

async function open(page, which, entries) {
  await page.goto(srv.base + "/shell?page=" + which);
  await page.evaluate((e) => window.__setState(e), entries);
  return page.frameLocator("#f");
}

test("approvals: message is shown verbatim as inert text", async ({ page }) => {
  const f = await open(page, "approvals", [entry("approvals", approvalsState())]);
  await expect(f.locator("pre")).toHaveText("do <img src=x onerror=window.__pwned=1> now");
  await expect(f.locator("pre img")).toHaveCount(0);
  expect(await page.evaluate(() => window.__pwned)).toBeUndefined();
});

test("approvals: approve needs a second deliberate click and sends confirmed", async ({ page }) => {
  const f = await open(page, "approvals", [entry("approvals", approvalsState())]);
  await f.getByRole("button", { name: "Approve…" }).click();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  await f.getByRole("button", { name: "Confirm approve" }).click();
  await expect.poll(() => page.evaluate(() => window.__actions)).toEqual([{ method: "approval.approve", params: { id: "aaaa1111", confirmed: true } }]);
});

test("approvals: cancelling the confirmation sends nothing", async ({ page }) => {
  const f = await open(page, "approvals", [entry("approvals", approvalsState())]);
  await f.getByRole("button", { name: "Approve…" }).click();
  await f.getByRole("button", { name: "Cancel" }).click();
  await expect(f.getByRole("button", { name: "Approve…" })).toBeVisible();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
});

test("approvals: deny sends the reason", async ({ page }) => {
  const f = await open(page, "approvals", [entry("approvals", approvalsState())]);
  await f.getByPlaceholder("reason (optional)").fill("not now");
  await f.getByRole("button", { name: "Deny" }).click();
  await expect.poll(() => page.evaluate(() => window.__actions)).toEqual([{ method: "approval.deny", params: { id: "aaaa1111", reason: "not now" } }]);
});

test("approvals: reads the {entries} shape too", async ({ page }) => {
  await page.goto(srv.base + "/shell?page=approvals");
  await page.evaluate((e) => { window.__shape = "entries"; window.__setState(e); }, [entry("approvals", approvalsState())]);
  await expect(page.frameLocator("#f").locator("pre")).toBeVisible({ timeout: 5000 });
});

test("approvals: a refusal of a non-dashboard login is shown", async ({ page }) => {
  const refusal = { method: "approval.approve", origin: "token", at: "2026-10-29T12:00:05Z" };
  const f = await open(page, "approvals", [entry("approvals", approvalsState({ refusal }))]);
  const alert = f.getByRole("alert");
  await expect(alert).toContainText("token");
  await expect(alert).toContainText("approve");
  await expect(alert).toContainText("dashboard passphrase login");
});

test("approvals: a refusal drops the local confirm step", async ({ page }) => {
  const f = await open(page, "approvals", [entry("approvals", approvalsState())]);
  await f.getByRole("button", { name: "Approve…" }).click();
  await expect(f.getByRole("button", { name: "Confirm approve" })).toBeVisible();
  const refusal = { method: "approval.approve", origin: "token", at: "2026-10-29T12:00:05Z" };
  await page.evaluate((e) => window.__setState(e), [entry("approvals", approvalsState({ refusal }))]);
  await expect(f.getByRole("alert")).toBeVisible({ timeout: 5000 });
  await expect(f.getByRole("button", { name: "Confirm approve" })).toHaveCount(0);
  await expect(f.getByRole("button", { name: "Approve…" })).toBeVisible();
});

test("approvals: no refusal banner without a refusal", async ({ page }) => {
  const f = await open(page, "approvals", [entry("approvals", approvalsState())]);
  await expect(f.locator("pre")).toBeVisible();
  await expect(f.getByRole("alert")).toHaveCount(0);
});

test("approvals: typed reason survives a state refresh that changed nothing", async ({ page }) => {
  const f = await open(page, "approvals", [entry("approvals", approvalsState())]);
  const input = f.getByPlaceholder("reason (optional)");
  await input.fill("typing");
  await page.evaluate(() => window.__setState([{ plugin_id: "io.cwrau.wakeup", slot: "page", id: "approvals", payload: { ...window.__state[0].payload, now: "2026-10-29T12:00:09Z" } }]));
  await page.waitForTimeout(2500);
  await expect(input).toHaveValue("typing");
});

test("approvals: deep link focuses the card", async ({ page }) => {
  const f = await open(page, "approvals", [entry("approvals", approvalsState())]);
  await expect(f.locator("pre")).toBeVisible();
  await page.evaluate(() => window.__context({ link: "aaaa1111" }));
  await expect(f.locator(".card")).toHaveCSS("outline-style", "solid");
});

const wakeupsState = () => ({
  version: 1, now: "2026-10-29T12:00:00Z", more: 0,
  items: [{ id: "20261029-100000-abcd", session: "s1", title: "Alpha", kind: "recurring", spec: "Mon 09:00", next: "2026-11-02T09:00:00Z", conditions: ["work.target"], limits: ["weekly>90"], deferredSince: "2026-10-29T08:00:00Z", runs: 3, lastFired: "", message: "<b>bold?</b>", cut: false }],
});

test("wakeups: item rendered as inert text with conditions", async ({ page }) => {
  const f = await open(page, "wakeups", [entry("wakeups", wakeupsState())]);
  await expect(f.getByText("<b>bold?</b>")).toBeVisible();
  await expect(f.locator("b")).toHaveCount(0);
  await expect(f.getByText("work.target")).toBeVisible();
  await expect(f.getByText("Alpha")).toBeVisible();
});

test("wakeups: cancel needs confirmation and sends the id", async ({ page }) => {
  const f = await open(page, "wakeups", [entry("wakeups", wakeupsState())]);
  await f.getByRole("button", { name: "Cancel wakeup…" }).click();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  await f.getByRole("button", { name: "Confirm cancel" }).click();
  await expect.poll(() => page.evaluate(() => window.__actions)).toEqual([{ method: "wakeup.cancel", params: { id: "20261029-100000-abcd" } }]);
});

test("wakeups: keep abandons the cancel", async ({ page }) => {
  const f = await open(page, "wakeups", [entry("wakeups", wakeupsState())]);
  await f.getByRole("button", { name: "Cancel wakeup…" }).click();
  await f.getByRole("button", { name: "Keep" }).click();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  await expect(f.getByRole("button", { name: "Cancel wakeup…" })).toBeVisible();
});

test("approvals: invisible and direction-changing characters are shown escaped", async ({ page }) => {
  const sneaky = "rm -rf ‮/ ten​x \u{e0041}";
  const state = approvalsState({ pending: [approval("bbbb2222", sneaky)] });
  const f = await open(page, "approvals", [entry("approvals", state)]);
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
  const f = await open(page, "approvals", [entry("approvals", approvalsState({ pending: [item] }))]);
  const card = await f.locator(".card").innerText();
  expect(card).toContain("victim⟦U+202E⟧");
  expect(card).toContain("Wakeup⟦U+200B⟧ for x");
});

test("approvals: an edit shows the message that will run and the one it replaces", async ({ page }) => {
  const item = approval("dddd4444", "new text");
  item.current = "old text";
  const f = await open(page, "approvals", [entry("approvals", approvalsState({ pending: [item] }))]);
  await expect(f.locator("pre.message")).toHaveText("new text");
  await expect(f.locator("pre.current")).toHaveText("old text");
});

test("wakeups: hidden characters in a message are shown escaped", async ({ page }) => {
  const state = wakeupsState();
  state.items[0].message = "a‮b\u{e0041}c";
  const f = await open(page, "wakeups", [entry("wakeups", state)]);
  await expect(f.getByText("a⟦U+202E⟧b⟦U+E0041⟧c")).toBeVisible();
});

test("approvals: emoji selector is kept after a symbol but invisible selectors are escaped", async ({ page }) => {
  const msg = "ok ❤️ 1️⃣ bad x️ y᠋ z឴ w︀";
  const f = await open(page, "approvals", [entry("approvals", approvalsState({ pending: [approval("eeee5555", msg)] }))]);
  await expect(f.locator("pre.message")).toHaveText("ok ❤️ 1️⃣ bad x⟦U+FE0F⟧ y⟦U+180B⟧ z⟦U+17B4⟧ w⟦U+FE00⟧");
});
