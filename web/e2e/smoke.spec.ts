import AxeBuilder from "@axe-core/playwright";
import { expect, type Page, test } from "@playwright/test";

const routes = ["/", "/media", "/activity", "/arr", "/access", "/settings", "/account"];

async function loginAsDemoAdmin(page: Page) {
  await page.goto("/");
  const useAdmin = page.locator(".demo-login-account").first().getByRole("button");
  await expect(useAdmin).toBeVisible();
  await useAdmin.click();
  await page.locator('button[type="submit"]').click();
  await expect(page.locator(".demo-login-account")).toHaveCount(0);
}

test("demo smoke navigates all routes with zero errors, zero overflow, and no critical a11y issues", async ({
  page,
}) => {
  const consoleErrors: string[] = [];
  const pageErrors: string[] = [];
  page.on("console", (msg) => {
    if (msg.type() === "error") {
      consoleErrors.push(msg.text());
    }
  });
  page.on("pageerror", (err) => {
    pageErrors.push(err.message);
  });

  await loginAsDemoAdmin(page);

  for (const route of routes) {
    await page.goto(route, { waitUntil: "domcontentloaded" });
    await expect(page.locator("main")).toBeVisible();

    const overflow = await page.evaluate(() => ({
      scrollWidth: document.documentElement.scrollWidth,
      innerWidth: window.innerWidth,
    }));
    expect(
      overflow.scrollWidth,
      `horizontal overflow on ${route} (${overflow.scrollWidth} > ${overflow.innerWidth})`,
    ).toBeLessThanOrEqual(overflow.innerWidth + 1);

    const a11y = await new AxeBuilder({ page }).analyze();
    const critical = a11y.violations.filter((v) => v.impact === "critical");
    expect(
      critical.map((v) => `${v.id}: ${v.help}`),
      `critical axe violations on ${route}`,
    ).toEqual([]);
  }

  expect(consoleErrors, "console.error messages").toEqual([]);
  expect(pageErrors, "uncaught pageerror messages").toEqual([]);
});
