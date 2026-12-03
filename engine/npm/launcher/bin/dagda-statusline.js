#!/usr/bin/env node
// the status line hook. The Node launcher costs more per render than the
// binary itself, so the release binary on PATH is the faster choice.
require("./launch.js")("dagda-statusline");
