import { expect, type Page } from "@playwright/test";
import { deleteGuest, fetchJoinCode, login, MARGIN_S, MATCH_S, ridePanel, SCREENSHOTS, settled, test, watchPage } from "./helpers";

test.setTimeout((MATCH_S + 4 * MARGIN_S) * 1000);

/** The stored guest's refresh token, kept in test memory only to delete the guest afterwards. */
function storedRefreshToken(page: Page): Promise<string | undefined> {
  return page.evaluate(() => {
    const raw = localStorage.getItem("hail.guest");
    return raw ? (JSON.parse(raw) as { refreshToken?: string }).refreshToken : undefined;
  });
}

/** The stored guest's identity, never its tokens. */
function storedGuest(page: Page): Promise<{ id: string; name: string } | null> {
  return page.evaluate(() => {
    const raw = localStorage.getItem("hail.guest");
    const guest = raw ? (JSON.parse(raw) as { guest?: { id: string; name: string } }).guest : undefined;
    return guest ? { id: guest.id, name: guest.name } : null;
  });
}

test("a guest joins from the code, books until a driver is assigned, cancels and resumes after a reload", async ({ page, theme, isMobile }, info) => {
  test.skip(!isMobile, "the audience joins on phones");
  const seen = watchPage(page);
  const shot = (name: string) => page.screenshot({ path: `${SCREENSHOTS}${info.project.name}/join-${name}.png`, fullPage: true });
  // The guest deletes itself at the end, so runs never pile up towards the cap.
  let refreshToken: string | undefined;
  try {
    const { code } = await fetchJoinCode();
    await page.addInitScript((t) => localStorage.setItem("hail.theme", t), theme);
    await page.goto(`/join?${new URLSearchParams({ code })}`);
    const start = page.getByRole("button", { name: "Start riding" });
    await expect(start).toBeVisible();
    await shot("01-start");

    await start.click();
    await page.waitForURL((url) => url.pathname === "/ride");
    refreshToken = await storedRefreshToken(page);
    const guest = await storedGuest(page);
    expect(guest, "guest stored after joining").not.toBeNull();
    await expect(page.getByRole("button", { name: "Account menu" })).toHaveText("G");

    const panel = ridePanel(page);
    await expect(panel.getByRole("heading", { name: "Where to?" })).toBeVisible();
    await panel.getByRole("combobox", { name: "Drop-off" }).fill("Ferry Building");
    await panel.getByRole("option").first().click();
    await expect(panel.getByText(/ · about .* trip$/)).toBeVisible();
    await panel.getByRole("button", { name: "See price" }).click();
    const confirm = panel.getByRole("button", { name: "Confirm ride" });
    await expect(confirm).toBeEnabled();
    await confirm.click();
    await expect(panel.getByText("Driver arriving", { exact: true })).toBeVisible({ timeout: MATCH_S * 1000 });
    await settled(page);
    await shot("02-arriving");

    // The arriving sheet peeks; Cancel is reached by expanding it, as a rider would.
    const grabber = page.locator(".sheet__grabber");
    await grabber.click();
    await expect(grabber).toHaveAttribute("aria-expanded", "true");
    await settled(page, { camera: false });
    await panel.getByRole("button", { name: "Cancel", exact: true }).click();
    await panel.getByRole("button", { name: "Cancel ride" }).click();
    await expect(panel.getByRole("heading", { name: "Your ride was cancelled" })).toBeVisible();
    await settled(page, { camera: false });
    await shot("03-cancelled");

    await page.reload();
    await expect(panel).toBeVisible();
    expect(new URL(page.url()).pathname, "resumed on /ride, not sent to sign in").toBe("/ride");
    expect(await storedGuest(page), "same guest after the reload").toEqual(guest);
    await page.getByRole("button", { name: "Account menu" }).click();
    await expect(page.getByRole("menu")).toContainText(guest!.name);
    await shot("04-resumed");

    expect(seen.errors, "console errors").toEqual([]);
    expect(seen.foreign, "requests to other origins").toEqual([]);
  } finally {
    // The app may have refreshed since joining; its latest token is preferred when the page can still answer.
    const token = (await storedRefreshToken(page).catch(() => undefined)) ?? refreshToken;
    if (token) await deleteGuest(token);
  }
});

test("the presenter's join page shows the audience QR code", async ({ page, theme, isMobile }, info) => {
  test.skip(isMobile, "the presenter shows the code on a desktop screen");
  const seen = watchPage(page);
  const join = await fetchJoinCode();
  await page.addInitScript((t) => localStorage.setItem("hail.theme", t), theme);
  await login(page, "ops", "/ops/join");

  const panel = page.getByRole("region", { name: "Audience join" });
  await expect(panel.getByRole("img", { name: `QR code for ${join.joinUrl}` })).toBeVisible();
  await expect(panel.getByText(join.code, { exact: true })).toBeVisible();
  await expect(panel.getByText(join.joinUrl, { exact: true })).toBeVisible();
  await expect(panel.getByText(new RegExp(`^\\d+ of ${join.cap} joined$`))).toBeVisible();
  await expect(panel.getByRole("button", { name: "Rotate code" })).toBeEnabled();

  expect(seen.errors, "console errors").toEqual([]);
  expect(seen.foreign, "requests to other origins").toEqual([]);
  await page.screenshot({ path: `${SCREENSHOTS}${info.project.name}/join-01-presenter.png`, fullPage: true });
});
