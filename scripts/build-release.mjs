#!/usr/bin/env node
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { createReadStream, mkdirSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import process from "node:process";
import { fileURLToPath } from "node:url";

const TARGETS = [
  { goos: "windows", goarch: "amd64", ext: ".exe" },
  { goos: "windows", goarch: "arm64", ext: ".exe" },
  { goos: "linux", goarch: "amd64", ext: "" },
  { goos: "linux", goarch: "arm64", ext: "" },
  { goos: "darwin", goarch: "amd64", ext: "" },
  { goos: "darwin", goarch: "arm64", ext: "" },
];

function parseArgs(argv) {
  const opts = {
    outDir: path.resolve("dist", "release"),
    version: process.env.ONNO_VERSION || "0.1.0-dev",
    skipWebBuild: false,
  };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === "--out-dir" && i + 1 < argv.length) {
      opts.outDir = path.resolve(argv[++i]);
    } else if (a === "--version" && i + 1 < argv.length) {
      opts.version = argv[++i];
    } else if (a === "--skip-web-build") {
      opts.skipWebBuild = true;
    } else if (a === "-h" || a === "--help") {
      console.log(
        "Usage: node scripts/build-release.mjs [--out-dir <dir>] [--version <ver>] [--skip-web-build]"
      );
      process.exit(0);
    } else {
      throw new Error(`Unknown argument: ${a}`);
    }
  }
  return opts;
}

function sha256File(filePath) {
  return new Promise((resolve, reject) => {
    const hash = createHash("sha256");
    const stream = createReadStream(filePath);
    stream.on("data", (chunk) => hash.update(chunk));
    stream.on("end", () => resolve(hash.digest("hex")));
    stream.on("error", reject);
  });
}

async function main() {
  const opts = parseArgs(process.argv.slice(2));
  const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

  if (!opts.skipWebBuild) {
    console.log("Building embedded Web UI (web/dist)...");
    const npmCmd = process.platform === "win32" ? "npm.cmd" : "npm";
    execFileSync(npmCmd, ["run", "build"], {
      cwd: path.join(repoRoot, "web"),
      stdio: "inherit",
      shell: process.platform === "win32",
    });
  }

  mkdirSync(opts.outDir, { recursive: true });
  const checksumLines = [];

  for (const t of TARGETS) {
    const asset = `onno-${t.goos}-${t.goarch}${t.ext}`;
    const outPath = path.join(opts.outDir, asset);
    console.log(`Building ${asset} (CGO_ENABLED=0)...`);
    execFileSync(
      "go",
      [
        "build",
        "-trimpath",
        "-ldflags",
        `-s -w -X main.Version=${opts.version}`,
        "-o",
        outPath,
        "./cmd/onno",
      ],
      {
        cwd: repoRoot,
        stdio: "inherit",
        env: {
          ...process.env,
          CGO_ENABLED: "0",
          GOOS: t.goos,
          GOARCH: t.goarch,
        },
      }
    );

    const digest = await sha256File(outPath);
    const size = statSync(outPath).size;
    checksumLines.push(`${digest}  ${asset}`);
    console.log(`  -> ${asset} (${size} bytes) sha256=${digest}`);
  }

  checksumLines.sort((a, b) => a.split("  ")[1].localeCompare(b.split("  ")[1]));
  const sumsPath = path.join(opts.outDir, "SHA256SUMS");
  writeFileSync(sumsPath, `${checksumLines.join("\n")}\n`, "utf8");
  console.log(`Wrote ${sumsPath} (${checksumLines.length} entries).`);
}

main().catch((err) => {
  console.error(`build-release failed: ${err.message}`);
  process.exit(1);
});
