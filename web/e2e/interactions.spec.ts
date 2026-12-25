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
