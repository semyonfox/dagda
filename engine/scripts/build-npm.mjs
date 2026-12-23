#!/usr/bin/env node

import { execFileSync } from "node:child_process";
import { cpSync, mkdirSync, rmSync, writeFileSync, chmodSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const engineDir = resolve(here, "..");
const distDir = join(engineDir, "dist", "npm");

const VERSION = process.env.DAGDA_VERSION ?? "0.1.0";
const SCOPE = "@dagda";

const TARGETS = [
  { goos: "linux", goarch: "amd64", os: "linux", cpu: "x64" },
  { goos: "linux", goarch: "arm64", os: "linux", cpu: "arm64" },
  { goos: "darwin", goarch: "amd64", os: "darwin", cpu: "x64" },
  { goos: "darwin", goarch: "arm64", os: "darwin", cpu: "arm64" },
  { goos: "windows", goarch: "amd64", os: "win32", cpu: "x64" },
  { goos: "windows", goarch: "arm64", os: "win32", cpu: "arm64" },
];

const common = {
  version: VERSION,
  license: "MIT",
  repository: {
    type: "git",
    url: "git+https://github.com/semyonfox/dagda.git",
  },
};

function build() {
  rmSync(distDir, { recursive: true, force: true });
  mkdirSync(distDir, { recursive: true });

  const optionalDependencies = {};

  for (const t of TARGETS) {
    const pkgName = `${SCOPE}/engine-${t.os}-${t.cpu}`;
    const pkgDir = join(distDir, ...pkgName.split("/"));
    const binDir = join(pkgDir, "bin");
    mkdirSync(binDir, { recursive: true });

    const exe = (name) => (t.os === "win32" ? `${name}.exe` : name);

    process.stderr.write(`building ${t.goos}/${t.goarch} … `);
    execFileSync(
      "go",
      [
        "build",
        "-trimpath",
        // stripping symbols and DWARF reduces download size by roughly half
        "-ldflags",
        `-s -w -X github.com/semyonfox/dagda/engine/internal/cli.Version=${VERSION}`,
        // a directory output takes both commands in one build
        "-o",
        binDir + "/",
        "./cmd/dagda",
        "./cmd/dagda-statusline",
      ],
      {
        cwd: engineDir,
        env: {
          ...process.env,
          GOOS: t.goos,
          GOARCH: t.goarch,
          CGO_ENABLED: "0", // fully static: no glibc version floor
        },
        stdio: ["ignore", "ignore", "inherit"],
      }
    );
    if (t.os !== "win32") {
      for (const name of ["dagda", "dagda-statusline"]) chmodSync(join(binDir, exe(name)), 0o755);
    }
    process.stderr.write("ok\n");

    writeFileSync(
      join(pkgDir, "package.json"),
      JSON.stringify(
        {
          name: pkgName,
          ...common,
          description: `dagda engine binary for ${t.os}-${t.cpu}`,
          os: [t.os],
          cpu: [t.cpu],
          files: ["bin"],
        },
        null,
        2
      ) + "\n"
    );
    cpSync(join(engineDir, "..", "LICENSE"), join(pkgDir, "LICENSE"));
    optionalDependencies[pkgName] = VERSION;
  }

  const launcherSrc = join(engineDir, "npm", "launcher");
  const launcherDir = join(distDir, "dagda");
  mkdirSync(launcherDir, { recursive: true });
  cpSync(join(launcherSrc, "bin"), join(launcherDir, "bin"), { recursive: true });
  chmodSync(join(launcherDir, "bin", "dagda.js"), 0o755);
  chmodSync(join(launcherDir, "bin", "dagda-statusline.js"), 0o755);

  writeFileSync(
    join(launcherDir, "package.json"),
    JSON.stringify(
      {
        name: "dagda",
        ...common,
        description:
          "Local token and cost telemetry for AI coding agents. Reads logs already on disk and checks for pricing updates every six hours unless offline.",
        keywords: ["ai", "agents", "claude", "codex", "tokens", "cost", "observability", "ccusage"],
        bin: {
          dagda: "bin/dagda.js",
          "dagda-statusline": "bin/dagda-statusline.js",
        },
        files: ["bin", "README.md"],
        optionalDependencies,
        engines: { node: ">=18" },
      },
      null,
      2
    ) + "\n"
  );

  cpSync(join(engineDir, "..", "LICENSE"), join(launcherDir, "LICENSE"));
  const readme = join(engineDir, "README.md");
  try {
    cpSync(readme, join(launcherDir, "README.md"));
  } catch {
  }

  process.stderr.write(`\nwrote ${distDir}\n`);
  process.stderr.write(`  dagda@${VERSION} + ${TARGETS.length} binary packages\n`);
}

build();
