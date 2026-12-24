import { execFileSync } from "node:child_process";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const webRoot = path.resolve(scriptDir, "..");
const repoRoot = path.resolve(webRoot, "..");
const openApiPath = path.join(repoRoot, "api", "openapi.yaml");
const outputPath = path.join(
  webRoot,
  "src",
  "lib",
  "api",
  "generated",
  "schema.d.ts",
);
const cliEntrypoint = path.join(
  webRoot,
  "node_modules",
  "openapi-typescript",
  "bin",
  "cli.js",
);

const checkMode = process.argv.includes("--check");

if (!existsSync(openApiPath)) {
  console.error(`error: OpenAPI source not found at ${openApiPath}`);
  process.exit(1);
}

if (!existsSync(cliEntrypoint)) {
  console.error(
    "error: openapi-typescript is not installed; run `npm install` in web/ first",
  );
  process.exit(1);
}

const rawOutput = execFileSync(
  process.execPath,
  [cliEntrypoint, openApiPath],
  {
    cwd: webRoot,
    encoding: "utf8",
    maxBuffer: 32 * 1024 * 1024,
    stdio: ["ignore", "pipe", "pipe"],
  },
);

const normalizedGenerated = rawOutput.replace(/\r\n/g, "\n");

if (checkMode) {
  if (!existsSync(outputPath)) {
    console.error(
      `error: generated OpenAPI types file is missing at ${outputPath}; run \`npm run api:generate\``,
    );
    process.exit(1);
  }
  const existing = readFileSync(outputPath, "utf8").replace(/\r\n/g, "\n");
  if (existing !== normalizedGenerated) {
    console.error(
      "error: generated OpenAPI types are out of sync with api/openapi.yaml; run `npm run api:generate`",
    );
    process.exit(1);
  }
  console.log("OpenAPI TypeScript types are up to date.");
  process.exit(0);
}

mkdirSync(path.dirname(outputPath), { recursive: true });
writeFileSync(outputPath, normalizedGenerated, "utf8");
console.log(
  `Generated OpenAPI TypeScript types -> ${path.relative(webRoot, outputPath)}`,
);
