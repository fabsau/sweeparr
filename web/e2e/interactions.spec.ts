import { expect, type Page, test } from "@playwright/test";

async function loginAsDemoAdmin(page: Page) {
  await page.goto("/");
  const useAdmin = page.locator(".demo-login-account").first().getByRole("button");
  await expect(useAdmin).toBeVisible();
  await useAdmin.click();
  await page.locator('button[type="submit"]').click();
  await expect(page.locator(".demo-login-account")).toHaveCount(0);
}

test("media explorer search and table controls work without layout overflow", async ({ page }) => {
  await loginAsDemoAdmin(page);
  await page.goto("/media");
  await page.waitForLoadState("networkidle");

  const search = page.locator('input[type="search"], input[placeholder*="Search" i]').first();
  if (await search.isVisible()) {
    await search.fill("a");
    await search.fill("");
  }

  const overflow = await page.evaluate(() => ({
    scrollWidth: document.documentElement.scrollWidth,
    innerWidth: window.innerWidth,
  }));
  expect(overflow.scrollWidth).toBeLessThanOrEqual(overflow.innerWidth + 1);
});

test("settings tabs switch cleanly on desktop, tablet, and mobile", async ({ page }) => {
  await loginAsDemoAdmin(page);
  await page.goto("/settings");
  await page.waitForLoadState("networkidle");

  const tabs = page.getByRole("tab");
  const count = await tabs.count();
  for (let i = 0; i < Math.min(count, 4); i++) {
    await tabs.nth(i).click();
    await page.waitForTimeout(100);
    const overflow = await page.evaluate(() => ({
      scrollWidth: document.documentElement.scrollWidth,
      innerWidth: window.innerWidth,
    }));
    expect(overflow.scrollWidth).toBeLessThanOrEqual(overflow.innerWidth + 1);
  }
});

test("removing a library leaves it selectable and rebuilding restores its catalog", async ({ page }) => {
  await loginAsDemoAdmin(page);
  await page.goto("/settings/scanner");
  const music = page.getByRole("checkbox", { name: "Music", exact: true });
  const save = page.getByRole("button", { name: "Save Settings", exact: true });
  const status = async () => {
    const response = await page.request.get("/api/servers/demo/status");
    expect(response.ok()).toBeTruthy();
    return (await response.json()).libraries as { title: string; total: number }[];
  };
  await expect(music).toBeChecked();
  const toggle = async () => {
    await music.press("Space");
    await expect(save).toBeEnabled();
    const saved = page.waitForResponse(
      (response) => response.url().endsWith("/api/servers/demo/config") && response.request().method() === "PUT",
    );
    await save.click();
    expect((await saved).ok()).toBeTruthy();
    await expect(save).toBeDisabled();
  };
  await toggle();
  await page.reload();
  await expect(music).toBeAttached();
  await expect(music).not.toBeChecked();
  expect((await status()).map((library) => library.title)).not.toContain("Music");
  await toggle();
  await expect
    .poll(async () => (await status()).find((library) => library.title === "Music")?.total)
    .toBeGreaterThan(0);
});
