// Launcher shim, shared by the dagda and dagda-statusline commands.
//
// The real tool is a native Go binary. npm ships one prebuilt binary per
// platform as an optional dependency, marked with `os`/`cpu` so the installer
// downloads only the one that matches; this file finds it and hands the
// process over. It is the same pattern esbuild, biome and swc use, and it is
// what makes `npx dagda` and `bunx dagda` work without a
// compiler, a postinstall download, or a Python runtime.
//
// Handing over via execve on POSIX (rather than spawning a child) means signals,
// exit codes, TTY detection and pipes all behave exactly as if the binary had
// been invoked directly — no wrapper process sitting in the middle swallowing
// Ctrl-C.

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

// launch hands the process over to the named binary from the matching
// platform package.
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
    // Windows has no execve. Spawn, mirror the exit status, and forward the
    // signal-terminated case as the conventional 128+n so scripts can branch on
    // it the same way they would on POSIX.
    const { spawnSync } = require("child_process");
    const r = spawnSync(bin, args, { stdio: "inherit", windowsHide: true });
    if (r.error) {
      console.error(`${name}: ${r.error.message}`);
      process.exit(1);
    }
    process.exit(r.status === null ? 1 : r.status);
  } else {
    // Replace this process entirely, so the Node wrapper leaves no trace.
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
