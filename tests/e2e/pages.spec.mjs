import { test, expect } from "@playwright/test";
import { start } from "./host.mjs";

let srv;
test.beforeAll(async () => { srv = await start(); });
test.afterAll(() => srv.server.close());

const PLUGIN = "io.cwrau.wakeup";
const entry = (id, payload) => ({ plugin_id: PLUGIN, slot: "page", id, payload });

const decision = (id, requester, target, summary, outcome = "approved", extra = {}) => ({
  id, requester, requesterSession: requester, target, targetSession: target, summary, outcome, reason: "", at: "2026-10-29T11:00:00Z", ...extra,
});
const decisions = (history = []) => ({ version: 2, now: "2026-10-29T12:00:00Z", history });

const wakeup = (id, session, message, extra = {}) => ({
  id, session, title: "", kind: "recurring", spec: "Mon 09:00", next: "2026-11-02T09:00:00Z", conditions: [], limits: [], deferredSince: "", runs: 3, lastFired: "", message, cut: false, ...extra,
});
const wakeupsState = (items) => ({ version: 1, now: "2026-10-29T12:00:00Z", more: 0, items });
const sample = () => wakeupsState([wakeup("20261029-100000-abcd", "s1", "<b>bold?</b>", { title: "Alpha", conditions: ["work.target"], limits: ["weekly>90"], deferredSince: "2026-10-29T08:00:00Z" })]);

const combined = (d, wakeups) => [entry("wakeups", { version: 3, decisions: d, wakeups })];

async function open(page, entries, sessions = { sessions: [] }) {
  await page.goto(srv.base + "/shell?page=wakeups");
  await page.evaluate((s) => { window.__sessions = s; }, sessions);
  await page.evaluate((e) => window.__setState(e), entries);
  return page.frameLocator("#f");
}

test("page: no approval UI is left, only wakeups and the decision log", async ({ page }) => {
  const f = await open(page, combined(decisions([decision("h1", "r", "t", "old decision")]), sample()));
  await expect(f.locator("h2")).toHaveText(["Pending wakeups", "Recent decisions"]);
  await expect(f.getByRole("button", { name: /Approve|Deny|Confirm approve/ })).toHaveCount(0);
  await expect(f.getByText("old decision")).toBeVisible();
  await expect(f.getByText("transcript")).toBeVisible();
});

test("page: reads the {entries} shape too", async ({ page }) => {
  await page.goto(srv.base + "/shell?page=wakeups");
  await page.evaluate((e) => { window.__shape = "entries"; window.__setState(e); }, combined(decisions(), sample()));
  await expect(page.frameLocator("#f").getByText("Alpha")).toBeVisible({ timeout: 5000 });
});

test("page: state from the old version with an approvals section still renders", async ({ page }) => {
  const f = await open(page, [entry("wakeups", { version: 2, approvals: { pending: [{ id: "x" }], history: [] }, wakeups: sample() })]);
  await expect(f.getByText("Alpha")).toBeVisible();
  await expect(f.getByText("No decisions yet.")).toBeVisible();
});

test("wakeups: item rendered as inert text with conditions", async ({ page }) => {
  const f = await open(page, combined(decisions(), sample()));
  await expect(f.getByText("<b>bold?</b>")).toBeVisible();
  await expect(f.locator("b")).toHaveCount(0);
  await expect(f.getByText("work.target")).toBeVisible();
  await expect(f.getByText("Alpha")).toBeVisible();
});

test("wakeups: cancel needs confirmation and sends the id", async ({ page }) => {
  const f = await open(page, combined(decisions(), sample()));
  await f.getByRole("button", { name: "Cancel wakeup…" }).click();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  await f.getByRole("button", { name: "Confirm cancel" }).click();
  await expect.poll(() => page.evaluate(() => window.__actions)).toEqual([{ method: "wakeup.cancel", params: { id: "20261029-100000-abcd" } }]);
});

test("wakeups: keep abandons the cancel", async ({ page }) => {
  const f = await open(page, combined(decisions(), sample()));
  await f.getByRole("button", { name: "Cancel wakeup…" }).click();
  await f.getByRole("button", { name: "Keep" }).click();
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  await expect(f.getByRole("button", { name: "Cancel wakeup…" })).toBeVisible();
});

test("wakeups: hidden characters in a message are shown escaped", async ({ page }) => {
  const f = await open(page, combined(decisions(), wakeupsState([wakeup("w1", "s1", "a‮b\u{e0041}c")])));
  await expect(f.getByText("a⟦U+202E⟧b⟦U+E0041⟧c")).toBeVisible();
});

test("wakeups: emoji selector is kept after a symbol but invisible selectors are escaped", async ({ page }) => {
  const f = await open(page, combined(decisions(), wakeupsState([wakeup("w1", "s1", "ok ❤️ 1️⃣ bad x️ y᠋ z឴ w︀")])));
  await expect(f.locator("pre")).toHaveText("ok ❤️ 1️⃣ bad x⟦U+FE0F⟧ y⟦U+180B⟧ z⟦U+17B4⟧ w⟦U+FE00⟧");
});

test("decisions: hidden characters and markup in a summary stay inert text", async ({ page }) => {
  const f = await open(page, combined(decisions([decision("h1", "r", "t", "Wakeup​ for <img src=x onerror=window.__pwned=1>", "denied")]), wakeupsState([])));
  await expect(f.getByText("Wakeup⟦U+200B⟧ for <img src=x onerror=window.__pwned=1>")).toBeVisible();
  await expect(f.locator("img")).toHaveCount(0);
  expect(await page.evaluate(() => window.__pwned)).toBeUndefined();
});

test("page: a missing wakeup section says so", async ({ page }) => {
  const f = await open(page, combined(decisions(), undefined));
  await expect(f.getByRole("heading", { name: "Recent decisions" })).toBeVisible({ timeout: 5000 });
  await expect(f.getByText("No data yet.")).toBeVisible();
});

test("page: a truncated wakeup list is announced", async ({ page }) => {
  const f = await open(page, [entry("wakeups", { version: 3, decisions: decisions(), truncated: "wakeups" })]);
  await expect(f.getByText("does not fit into the page")).toBeVisible();
});

const live = { sessions: [{ id: "req", title: "Requester" }, { id: "tgt", title: "Target" }, { id: "gone", title: "Old", trashed: true }, { id: "bad id", title: "Spaces" }] };

test("sessions: a wakeup's session and the decision log open their session through the bridge only", async ({ page }) => {
  const f = await open(page, combined(decisions([decision("h1", "req", "gone", "old")]), wakeupsState([wakeup("w1", "tgt", "m")])), live);
  await expect(f.locator("a.session")).toHaveText(["tgt", "req"]);
  await expect(f.locator("a.session").first()).toHaveAttribute("href", "#");
  await f.locator("a.session", { hasText: "req" }).click();
  await f.locator("a.session", { hasText: "tgt" }).click();
  await expect.poll(() => page.evaluate(() => window.__opened)).toEqual([{ id: "req" }, { id: "tgt" }]);
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
  expect(page.url()).toContain("/shell?page=wakeups");
});

test("sessions: trashed, unknown and malformed ids are plain text", async ({ page }) => {
  const history = [decision("h1", "gone", "nobody", "a"), decision("h2", "bad id", "javascript:x", "b")];
  const f = await open(page, combined(decisions(history), wakeupsState([])), live);
  await expect(f.getByText("javascript:x")).toBeVisible();
  await expect(f.locator("a")).toHaveCount(0);
});

test("sessions: a link comes from the id field, never from titles or message text", async ({ page }) => {
  const f = await open(page, combined(decisions([decision("h1", "Requester", "", "Wakeup for req: /session/req", "approved", { requesterSession: "", targetSession: "" })]),
    wakeupsState([wakeup("w1", "", "see /session/tgt and [x](/session/req)", { title: "req" })])), live);
  await expect(f.getByText("see /session/tgt and [x](/session/req)")).toBeVisible({ timeout: 5000 });
  await expect(f.getByText("Wakeup for req: /session/req")).toBeVisible();
  await expect(f.locator("a")).toHaveCount(0);
});

test("sessions: a session trashed after render stops opening on click", async ({ page }) => {
  const f = await open(page, combined(decisions(), wakeupsState([wakeup("w1", "req", "m")])), live);
  const req = f.locator("a.session", { hasText: "req" });
  await expect(req).toBeVisible();
  await page.evaluate(() => { window.__sessions = { sessions: [{ id: "req", title: "Requester", trashed: true }] }; });
  await req.click();
  await expect(f.locator("a.session")).toHaveCount(0);
  expect(await page.evaluate(() => window.__opened)).toEqual([]);
});

const meta = {
  sessions: [
    { id: "req", title: "Alpha builder", project_path: "/work/alpha-proj", worktree: { branch: "feat/alpha-x", main_repo_path: "/repos/alpha-main" } },
    { id: "tgt", title: "Beta runner", project_path: "/work/beta-proj", workspace_repos: [{ source_path: "/src/one", branch: "multi-branch-1", worktree_path: "/wt/one" }, { source_path: "/src/two", branch: "multi-branch-2", worktree_path: "/wt/two" }] },
    { id: "other", title: "Gamma", project_path: "/work/gamma" },
    { id: "other2", title: "Delta", project_path: "/work/delta" },
  ],
};

const twoWakeups = () => wakeupsState([wakeup("aa11", "req", "msg aa11"), wakeup("bb22", "other", "msg bb22")]);
const cards = (f) => f.locator(".card");

test("filter: a session link value fills the field and hides the rest with a visible count", async ({ page }) => {
  const f = await open(page, combined(decisions(), twoWakeups()), meta);
  await expect(cards(f)).toHaveCount(2);
  await page.evaluate(() => window.__context({ link: "session.req" }));
  await expect(f.getByLabel("Filter")).toHaveValue("req");
  await expect(cards(f)).toHaveCount(1);
  await expect(f.getByRole("status")).toHaveText(/1 items hidden by the filter/);
  await f.getByRole("button", { name: "Show all" }).click();
  await expect(f.getByLabel("Filter")).toHaveValue("");
  await expect(cards(f)).toHaveCount(2);
  await expect(f.getByRole("status")).toHaveCount(0);
});

test("filter: a link value that is not a session filter changes nothing", async ({ page }) => {
  const f = await open(page, combined(decisions(), twoWakeups()), meta);
  await page.evaluate(() => window.__context({ link: "bb22" }));
  await expect(f.getByLabel("Filter")).toHaveValue("");
  await expect(cards(f)).toHaveCount(2);
});

test("filter: later link pushes update the field, invalid ones are ignored", async ({ page }) => {
  const f = await open(page, combined(decisions(), twoWakeups()), meta);
  await page.evaluate(() => window.__link("session.other"));
  await expect(f.getByLabel("Filter")).toHaveValue("other");
  await page.evaluate(() => window.__link("session.bad id"));
  await page.evaluate(() => window.__link(null));
  await expect(f.getByLabel("Filter")).toHaveValue("other");
});

const filterWakeups = () => wakeupsState([wakeup("aa11", "req", "msg aa11"), wakeup("ab12", "tgt", "msg ab12"), wakeup("bb22", "other2", "msg bb22")]);

for (const [term, shown] of [
  ["req", ["aa11"]], ["alpha builder", ["aa11"]], ["ALPHA", ["aa11"]], ["alpha-proj", ["aa11"]], ["feat/alpha-x", ["aa11"]], ["alpha-main", ["aa11"]],
  ["beta-proj", ["ab12"]], ["multi-branch-2", ["ab12"]], ["/wt/one", ["ab12"]], ["/src/two", ["ab12"]],
  ["delta", ["bb22"]], ["alpha delta", []], ["proj", ["aa11", "ab12"]],
]) {
  test(`filter: "${term}" matches ${JSON.stringify(shown)} over id, title, project, worktree, branch and workspace repos`, async ({ page }) => {
    const f = await open(page, combined(decisions(), filterWakeups()), meta);
    await expect(cards(f)).toHaveCount(3, { timeout: 5000 });
    await f.getByLabel("Filter").fill(term);
    await expect(cards(f)).toHaveCount(shown.length);
    for (const id of shown) await expect(f.locator(".card", { hasText: "msg " + id })).toHaveCount(1);
  });
}

test("filter: text is matched literally, markup and regex characters do nothing", async ({ page }) => {
  const f = await open(page, combined(decisions(), twoWakeups()), meta);
  for (const term of [".*", "(", "[a-z]+", "\\", "a|b", "<img src=x onerror=window.__pwned=1>"]) {
    await f.getByLabel("Filter").fill(term);
    await expect(cards(f)).toHaveCount(0);
    await expect(f.getByRole("status")).toContainText("2 items hidden by the filter");
  }
  await expect(f.locator("img")).toHaveCount(0);
  expect(await page.evaluate(() => window.__pwned)).toBeUndefined();
});

test("filter: filtering sends nothing and keeps a started cancel as it was", async ({ page }) => {
  const f = await open(page, combined(decisions(), twoWakeups()), meta);
  await f.locator(".card", { hasText: "msg aa11" }).getByRole("button", { name: "Cancel wakeup…" }).click();
  await f.getByLabel("Filter").fill("delta");
  await expect(f.getByRole("button", { name: "Confirm cancel" })).toHaveCount(0);
  await f.getByLabel("Filter").fill("");
  await expect(f.getByRole("button", { name: "Confirm cancel" })).toHaveCount(1);
  expect(await page.evaluate(() => window.__actions)).toEqual([]);
});

test("filter: wakeups and decisions are filtered and counted as items", async ({ page }) => {
  const history = [decision("h1", "req", "tgt", "decided one"), decision("h2", "other", "other2", "decided two", "denied")];
  const f = await open(page, combined(decisions(history), twoWakeups()), meta);
  await f.getByLabel("Filter").fill("alpha");
  await expect(cards(f)).toHaveCount(1);
  await expect(f.getByText("decided one")).toBeVisible();
  await expect(f.getByText("decided two")).toHaveCount(0);
  await expect(f.getByRole("status")).toHaveText(/2 items hidden by the filter/);
});

test("filter: the typed text survives a state refresh", async ({ page }) => {
  const f = await open(page, combined(decisions(), twoWakeups()), meta);
  await f.getByLabel("Filter").fill("req");
  await page.evaluate((e) => window.__setState(e), combined(decisions(), wakeupsState([wakeup("cc33", "req", "msg cc33")])));
  await expect(f.locator(".card", { hasText: "msg cc33" })).toBeVisible({ timeout: 5000 });
  await expect(f.getByLabel("Filter")).toHaveValue("req");
});

test("filter: an unknown session still matches by its id text", async ({ page }) => {
  const f = await open(page, combined(decisions(), wakeupsState([wakeup("dd44", "ghost-1", "msg dd44")])), meta);
  await f.getByLabel("Filter").fill("ghost");
  await expect(cards(f)).toHaveCount(1);
  await expect(f.getByLabel("Filter")).toHaveAttribute("placeholder", "Filter by session, name, project, worktree or branch");
});
