import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { Plugin } from "vite";
import { en } from "../src/locales/en.ts";
import { de } from "../src/locales/de.ts";
import { fr } from "../src/locales/fr.ts";
import { it } from "../src/locales/it.ts";
import { es } from "../src/locales/es.ts";

export function pwaAssets(): Plugin {
  return {
    name: "sweeparr-pwa",
    apply: "build",
    generateBundle(_, bundle) {
      const read = (path: string) => readFileSync(fileURLToPath(new URL(path, import.meta.url)), "utf8");
      const translations = Object.fromEntries(
        Object.entries({ en, de, fr, it, es }).map(([language, locale]) => [
          language,
          {
            title: locale["pwa.offline_title"],
            body: locale["pwa.offline_body"],
            retry: locale["pwa.retry"],
          },
        ]),
      );
      const offline = read("offline.js").replace("__TRANSLATIONS__", JSON.stringify(translations));
      const html = read("../public/offline.html");
      const build = createHash("sha256")
        .update(offline)
        .update(html)
        .update(Object.keys(bundle).sort().join("\n"))
        .digest("hex")
        .slice(0, 20);
      this.emitFile({ type: "asset", fileName: "offline.js", source: offline });
      this.emitFile({ type: "asset", fileName: "sw.js", source: read("sw.js").replace("__BUILD__", build) });
    },
  };
}
