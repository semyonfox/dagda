// ADR-0004

const { platform, arch } = process;

const PACKAGES = {
  "darwin arm64": "@dagda/engine-darwin-arm64",
  "darwin x64": "@dagda/engine-darwin-x64",
  "linux arm64": "@dagda/engine-linux-arm64",
  "linux x64": "@dagda/engine-linux-x64",
  "win32 arm64": "@dagda/engine-win32-arm64",
  "win32 x64": "@dagda/engine-win32-x64",
};

function binaryPath(name) {
  const key = `${platform} ${arch}`;
  const pkg = PACKAGES[key];
  if (!pkg) {
    throw new Error(
      `dagda does not ship a prebuilt binary for ${key}.\n` +
        `Build from source instead:\n` +
        `  go install github.com/semyonfox/dagda/engine/cmd/${name}@latest`
    );
  }
  const exe = platform === "win32" ? `${name}.exe` : name;
  try {
    return require.resolve(`${pkg}/bin/${exe}`);
  } catch {
    throw new Error(
      `dagda's binary package ${pkg} is missing.\n` +
        `This usually means the install ran with --no-optional or --omit=optional.\n` +
        `Reinstall without that flag, or run:\n` +
        `  npm install ${pkg}`
    );
  }
}

module.exports = function launch(name) {
  let bin;
  try {
    bin = binaryPath(name);
  } catch (err) {
    console.error(err.message);
    process.exit(1);
  }

  const args = process.argv.slice(2);

  if (platform === "win32") {
    // Windows has no execve. mirror the exit status so scripts can branch on it
    const { spawnSync } = require("child_process");
    const r = spawnSync(bin, args, { stdio: "inherit", windowsHide: true });
    if (r.error) {
      console.error(`${name}: ${r.error.message}`);
      process.exit(1);
    }
    process.exit(r.status === null ? 1 : r.status);
  } else {
    let execve;
    try {
      // Node 24 exposes execve natively; older versions fall back to spawn.
      ({ execve } = require("node:process"));
    } catch {
      execve = undefined;
    }
    if (typeof execve === "function") {
      try {
        execve(bin, [bin, ...args], process.env);
      } catch (err) {
        console.error(`${name}: ${err.message}`);
        process.exit(1);
      }
    } else {
      const { spawn } = require("child_process");
      const child = spawn(bin, args, { stdio: "inherit" });
      const signals = ["SIGINT", "SIGTERM", "SIGHUP"];
      const handlers = new Map(signals.map((signal) => [signal, () => child.kill(signal)]));
      for (const [signal, handler] of handlers) process.on(signal, handler);
      const removeHandlers = () => {
        for (const [signal, handler] of handlers) process.off(signal, handler);
      };
      child.on("error", (err) => {
        removeHandlers();
        console.error(`${name}: ${err.message}`);
        process.exit(1);
      });
      child.on("exit", (code, signal) => {
        removeHandlers();
        if (signal) {
          process.kill(process.pid, signal);
          return;
        }
        process.exit(code === null ? 1 : code);
      });
    }
  }
};
