# Dagda: where did your tokens go?

Dagda is a free command line tool for people who use Claude Code, Codex, Gemini and other coding agents. It reads the logs they keep on your machine and shows what they used and what that would cost at API list prices.

## Install

On Linux, or macOS 13 and newer:

```sh
os=$(uname -s | tr A-Z a-z)
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
curl -fsSL "https://github.com/semyonfox/dagda/releases/latest/download/dagda_${os}_${arch}.tar.gz" | tar -xz
mkdir -p ~/.local/bin
mv "dagda_${os}_${arch}/dagda" "dagda_${os}_${arch}/dagda-statusline" ~/.local/bin/
```

This puts `dagda` and `dagda-statusline` in `~/.local/bin`. If the shell can't find `dagda`, add that folder to `PATH`:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

On Windows, take `dagda_windows_amd64.zip` or `dagda_windows_arm64.zip` from the [latest release](https://github.com/semyonfox/dagda/releases/latest). Unpack it and put `dagda.exe` and `dagda-statusline.exe` in a folder on your `PATH`.

With Go 1.27.5 or newer:

```sh
go install github.com/semyonfox/dagda/engine/cmd/dagda@latest
```

That installs `dagda` alone, in `$(go env GOPATH)/bin`.

There is no Homebrew or npm package. `checksums.txt` is on the release page.

Then run `dagda`. There is no account or setup.

## What it shows

The output below is from Dagda 0.8.0 on made-up logs, trimmed to fit. Dollar figures are API list prices, not a bill. [How pricing works](https://github.com/semyonfox/dagda#accounting)

```text
$ dagda
 :: Summary

    Total cost                $130.09   at API list rates
    Turns                       3,396   across 99 sessions
    Tokens                     261.3M   cache read 92%

 :: Daily list cost by agent · latest 7 of 25 recorded days

  2026-12-23                   ######                    $3.94    9.9M
  2026-12-24                   ####################     $13.44   36.4M
  2026-12-25                   #################        $11.37   14.8M
  2026-12-26                   #                         $0.13    1.2M
  2026-12-27                   ######                    $3.91    5.3M
  2026-12-28                   ########                  $5.55   12.1M
  2026-12-29                   #########                 $5.72    9.6M
  ## claude   ## codex   ## gemini

 :: Models by list cost · top 5 of 5

  claude-opus-5-5              ####################     $73.22
  gpt-6.1-sol                  #########                $33.89
  claude-sonnet-5-6            ######                   $20.91
  gemini-2.5-flash             #                         $1.04
  claude-haiku-5-5             #                         $1.03
```

### What happened on Sunday?

Any day, split by agent and model. There are hourly, weekly and monthly versions too.

```text
$ dagda daily --group-by agent,model --last 3
 :: Usage by day

  DATE         AGENT      MODEL                   INPUT    OUTPUT     CACHE W      CACHE R        TOTAL     COST
  ──────────────────────────────────────────────────────────────────────────────────────────────────────────────
  2026-12-27   All                               79,445   117,929     304,453    4,765,513    5,267,340    $3.91
               - claude                           2,099   103,748     304,453    4,015,879    4,426,179    $3.53
                          - claude-opus-5-5       1,135    55,913     212,807    2,364,048    2,633,903    $2.66
                          - claude-sonnet-5-6       964    47,835      91,646    1,651,831    1,792,276    $0.87
               - codex                           77,346    14,181           —      749,634      841,161    $0.37
                          - gpt-6.1-sol          77,346    14,181           —      749,634      841,161    $0.37

  2026-12-28   All                               76,011   201,043     524,616   11,270,211   12,071,881    $5.55
               - claude                           4,485   185,143     524,616   10,565,852   11,280,096    $5.17
                          - claude-sonnet-5-6     3,496   144,123     383,199    8,760,511    9,291,329    $3.28
                          - claude-opus-5-5         989    41,020     141,417    1,805,341    1,988,767    $1.89
               - codex                           71,526    15,900           —      704,359      791,785    $0.37
                          - gpt-6.1-sol          71,526    15,900           —      704,359      791,785    $0.37

  2026-12-29   All                                3,668   149,477     355,746    9,120,859    9,629,750    $5.72
               - claude                           3,668   149,477     355,746    9,120,859    9,629,750    $5.72
                          - claude-opus-5-5       2,572   111,122     248,290    6,805,555    7,167,539    $4.84
                          - claude-sonnet-5-6     1,096    38,355     107,456    2,315,304    2,462,211    $0.89
  ──────────────────────────────────────────────────────────────────────────────────────────────────────────────
  Total                                         159,124   468,449   1,184,815   25,156,583   26,968,971   $15.17
  ──────────────────────────────────────────────────────────────────────────────────────────────────────────────
```

### Which calls missed the cache?

A long break makes an agent send its whole prompt again. Dagda lists each one and what it added.

```text
$ dagda turns --last 7 --limit 3
 :: Cache misses

  WHEN               AGENT    SESSION    MODEL             IDLE   RE-SENT   EXTRA
  ───────────────────────────────────────────────────────────────────────────────
  2026-12-27 16:46   claude   316c0b1d   claude-opus-5-5   1.4h    104.4K   $0.50
  2026-12-25 16:14   claude   fb8f5c20   claude-opus-5-5   1.2h     87.1K   $0.42
  2026-12-25 12:29   claude   f65dd0b2   claude-opus-5-5   1.4h     74.7K   $0.36
  ───────────────────────────────────────────────────────────────────────────────
```

### Which project drank the most?

Worktrees count towards their main checkout, so one repo is one row.

```text
$ dagda project --last 30 --compact
 :: Usage by project

  PROJECT       INPUT   OUTPUT   CACHE W   CACHE R    TOTAL      COST
  ───────────────────────────────────────────────────────────────────
  tidepool       4.8M     1.9M      3.8M    117.9M   128.3M    $59.01
  orbit          3.4M     1.5M      3.4M     87.4M    95.7M    $47.65
  bakery-site    1.0M   700.0K      1.7M     33.9M    37.3M    $23.43
  ───────────────────────────────────────────────────────────────────
  Total          9.2M     4.1M      8.9M    239.2M   261.3M   $130.09
  ───────────────────────────────────────────────────────────────────
```

### How close is my limit?

The plan windows each agent last wrote to its own logs. They are part of the main report.

```text
$ dagda
 :: Plan windows · as each agent last reported them

  AGENT   WINDOW   USED   RESETS      SEEN      PLAN
  ──────────────────────────────────────────────────
  codex   7d        61%   Thu 11:40   31h ago   pro
  ──────────────────────────────────────────────────
```

## 56 sources

amp, antigravity, claude, cline, cline-cli, codebuddy, codebuff, codewhale, codex, command-code, copilot, cursor, cursor-agent, devin, droid, dsh, forge, free-pi, gajae-code, gemini, goose, grok, hermes, ibm-bob, junie, kilo-code, kimchi, kimi, kimicode, kiro, lingtai-tui, mimo-code, mistral-vibe, muse, mux, omp, open-design, openclaude, openclaw, opencode, pi, qoder, quickdesk, qwen, raven, reasonix, roo-code, sable, senpi, vercel-gateway, warp, workbuddy, zcode, zed, zerostack, zoo-code.

Each keeps its own records in its own format. Dagda reads them where they are, drops the duplicates and prices each call at the list rate for that day.

## First commands

```sh
dagda                               # the last 30 days
dagda agents --installed            # which agents it found, and where
dagda daily --last 7                # one row for each day
dagda daily --group-by agent,model  # every day, split by agent and model
dagda project --last 30             # one row for each project
dagda turns --last 7                # the priciest calls and cache misses
dagda -a --json                     # all history as JSON for a script
```

`dagda help` lists every command, and `dagda help turns` explains one.

## What it touches

Usage stays on the machine. Dagda reads the logs coding agents already keep, and writes a cache to `~/.cache/dagda` on Linux, `~/Library/Caches/dagda` on macOS and `%LocalAppData%\dagda` on Windows.

It downloads a price list from GitHub at most once every six hours. `DAGDA_OFFLINE=1` turns that off. Only `dagda turns --otlp URL` sends calls anywhere, to the collector named in the command. `~/.dagda` holds your own prices and plans, if you wrote any.

## Uninstall

On Linux:

```sh
rm ~/.local/bin/dagda ~/.local/bin/dagda-statusline
rm -r ~/.cache/dagda
```

On macOS the cache is `~/Library/Caches/dagda`. On Windows, delete the two `.exe` files and `%LocalAppData%\dagda`. The download also leaves an unpacked `dagda_<os>_<arch>` folder where you ran it. If Claude Code uses `dagda-statusline`, take the `statusLine` entry out of `~/.claude/settings.json`.

## Links

- [Source](https://github.com/semyonfox/dagda)
- [Guide to every command](https://github.com/semyonfox/dagda/blob/main/engine/README.md)
- [What each source records, and its limits](https://github.com/semyonfox/dagda/blob/main/docs/provider-inventory.md)
- [Latest release](https://github.com/semyonfox/dagda/releases/latest)
- [MIT licence](https://github.com/semyonfox/dagda/blob/main/LICENSE)
- [Report a problem](https://github.com/semyonfox/dagda/issues)
- [More projects by Semyon Fox](https://semyon.ie/projects/)
