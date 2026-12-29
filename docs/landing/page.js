const theme = document.querySelector("#theme");
const system = matchMedia("(prefers-color-scheme: dark)");
theme.hidden = false;
theme.setAttribute("aria-pressed", String(system.matches));
system.addEventListener("change", () => {
  if (!document.documentElement.style.colorScheme) {
    theme.setAttribute("aria-pressed", String(system.matches));
  }
});
theme.addEventListener("click", () => {
  const dark = theme.getAttribute("aria-pressed") !== "true";
  document.documentElement.style.colorScheme = dark ? "dark" : "light";
  theme.setAttribute("aria-pressed", String(dark));
});

const copy = document.querySelector(".command button");
const code = document.querySelector(".command code");
const feedback = document.querySelector(".commands [role=status]");
copy.hidden = false;
copy.addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText(code.textContent);
    feedback.textContent = "Command copied.";
  } catch {
    const range = document.createRange();
    range.selectNodeContents(code);
    const selection = getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    feedback.textContent = "Clipboard unavailable. Use Copy on the selected command.";
  }
});

const integer = new Intl.NumberFormat("en-GB");
const usd = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD" });
const compact = new Intl.NumberFormat("en-US", { notation: "compact", maximumFractionDigits: 2 });
const agents = { codex: "Codex", claude: "Claude Code", gemini: "Gemini CLI" };
const categories = {
  input: "Fresh input",
  output: "Output",
  cache_read: "Cache reads",
  cache_write: "Cache writes",
  unclassified: "Unclassified",
};

// reasoning and one-hour writes are subsets of output and cache writes
function tokens({ usage }) {
  return Object.keys(categories).reduce((sum, key) => sum + (usage[key] ?? 0), 0);
}

function price({ cost, turns, unpriced }) {
  if (unpriced === turns) return "Unpriced";
  return usd.format(cost) + (unpriced ? "*" : "");
}

function cell(tag, text) {
  const element = document.createElement(tag);
  element.textContent = text;
  return element;
}

function detailsFor(agent) {
  const detail = document.createElement("tr");
  detail.id = "models-" + agent.key;
  detail.className = "detail";
  const content = detail.insertCell();
  content.colSpan = 3;
  for (const model of agent.breakdown) {
    const line = document.createElement("div");
    line.className = "model";
    line.append(
      cell("bdi", model.key === "(unknown)" ? "Unknown model" : model.key),
      cell("span", integer.format(tokens(model)) + " tokens, " + price(model)),
    );
    content.append(line);
  }
  const split = document.createElement("dl");
  for (const [key, name] of Object.entries(categories)) {
    if (key === "unclassified" && !agent.usage[key]) continue;
    const pair = document.createElement("div");
    pair.append(cell("dt", name), cell("dd", integer.format(agent.usage[key])));
    split.append(pair);
  }
  content.append(split);
  return detail;
}

function tableFor(day, byValue, expanded) {
  const table = document.createElement("table");
  table.setAttribute("aria-labelledby", "date");
  table.innerHTML = `
    <thead><tr>
      <th scope="col">Agent</th><th scope="col">Tokens</th><th scope="col">API list value</th>
    </tr></thead>`;
  const body = table.createTBody();
  for (const agent of [...day.breakdown].sort((a, b) => byValue(b) - byValue(a))) {
    const row = body.insertRow();
    const label = cell("th", "");
    label.scope = "row";
    const button = document.createElement("button");
    button.innerHTML = `
      <svg width="12" height="12" viewBox="0 0 12 12" aria-hidden="true"><path d="m4 2 4 4-4 4"/></svg>
      <span class="swatch"></span>`;
    button.lastElementChild.classList.add(agent.key);
    button.append(agents[agent.key]);
    const detail = detailsFor(agent);
    detail.hidden = !expanded.includes(detail.id);
    button.setAttribute("aria-expanded", String(!detail.hidden));
    button.setAttribute("aria-controls", detail.id);
    button.addEventListener("click", () => {
      detail.hidden = !detail.hidden;
      button.setAttribute("aria-expanded", String(!detail.hidden));
    });
    label.append(button);
    row.append(label, cell("td", integer.format(tokens(agent))), cell("td", price(agent)));
    body.append(detail);
  }
  const total = table.createTFoot().insertRow();
  total.append(cell("th", "Total"), cell("td", integer.format(tokens(day))), cell("td", price(day)));
  return table;
}

const days = document.querySelector("#days");
const metric = document.querySelector("#metric");
const rows = document.querySelector("#rows");
const scale = document.querySelector("#scale");
const hint = document.querySelector("#hint");
const time = document.querySelector("#date");
const calls = document.querySelector("#calls");
const insight = document.querySelector("#insight");
const coverage = document.querySelector("#coverage");
const announcement = document.querySelector("#announcement");

function showDay({ date, day }, byValue) {
  const expanded = time.textContent === date
    ? Array.from(rows.querySelectorAll(".detail:not([hidden])"), row => row.id)
    : [];
  time.textContent = date;
  if (!day) {
    calls.textContent = "";
    coverage.textContent = "";
    insight.textContent = "";
    rows.innerHTML = `
      <div class="no-data">
        <h3>No records for this day</h3>
        <p>A missing log can leave a gap even if you used an agent.</p>
        <button type="button">View Friday</button>
      </div>`;
    rows.querySelector("button").addEventListener("click", () => {
      const friday = days.querySelector('[value="2026-12-11"]');
      friday.click();
      friday.focus();
    });
    announcement.textContent = date + ". No records for this day.";
    return;
  }
  const count = integer.format(tokens(day));
  calls.textContent = day.turns + (day.turns === 1 ? " call" : " calls");
  rows.replaceChildren(tableFor(day, byValue, expanded));
  const top = day.breakdown.reduce((a, b) => byValue(a) >= byValue(b) ? a : b);
  const percent = share => Math.round(100 * share) + "%";
  insight.textContent = byValue === tokens
    ? `${percent(day.usage.cache_read / tokens(day))} of these tokens were cache reads.`
    : `${agents[top.key]} accounts for ${percent(top.cost / day.cost)} of the priced total.`;
  coverage.textContent = day.unpriced
    ? "* " + day.unpriced + " calls have no price. Their tokens still count."
    : "";
  announcement.textContent = `${date}. ${count} tokens. ${price(day)} API list value. ${insight.textContent} ${coverage.textContent}`;
}

function showWeek(report) {
  const week = [];
  for (let n = 7; n <= 13; n++) {
    // the report keys are local calendar dates, never instants in the viewer's time zone
    const key = "2026-12-" + String(n).padStart(2, "0");
    const date = new Date(key).toLocaleDateString("en-GB", {
      weekday: "long", day: "numeric", month: "short", timeZone: "UTC",
    });
    const day = report.rows.find(row => row.key === key);
    const label = document.createElement("label");
    const input = document.createElement("input");
    input.type = "radio";
    input.name = "day";
    input.value = key;
    input.checked = n === 10;
    input.setAttribute("aria-label", date + (day
      ? `, ${integer.format(tokens(day))} tokens, ${price(day)} API list value${day.unpriced ? ", partial" : ""}`
      : ", no records"));
    const bars = document.createElement("span");
    bars.className = "bars";
    bars.setAttribute("aria-hidden", "true");
    const name = cell("span", date.slice(0, 3));
    name.className = "day";
    label.append(input, bars, name);
    days.append(label);
    week.push({ date, day, bars, input });
  }

  function draw() {
    const dollars = metric.querySelector(":checked").value === "cost";
    const byValue = dollars ? item => item.cost : tokens;
    const format = dollars ? price : item => compact.format(tokens(item));
    const step = dollars ? 2 : 1000000;
    const peak = Math.max(...report.rows.map(byValue));
    const maximum = Math.ceil(peak / step) * step;
    scale.replaceChildren();
    for (let value = 0; value <= maximum; value += step) {
      const tick = document.createElement("span");
      tick.className = "tick";
      tick.style.bottom = (100 * value / maximum) + "%";
      tick.append(cell("span", (dollars ? "$" : "") + compact.format(value)));
      scale.append(tick);
    }
    for (const { day, bars } of week) {
      bars.replaceChildren();
      if (!day) {
        const empty = cell("span", "N/A");
        empty.className = "missing";
        bars.append(empty);
        continue;
      }
      for (const agent of Object.keys(agents)) {
        const part = day.breakdown.find(row => row.key === agent);
        if (!part) continue;
        const segment = document.createElement("span");
        segment.className = "segment " + agent;
        segment.style.height = (100 * byValue(part) / maximum) + "%";
        bars.append(segment);
      }
      const amount = cell("span", format(day));
      amount.className = byValue(day) === peak ? "amount peak" : "amount";
      bars.append(amount);
    }
    hint.textContent = dollars
      ? "* Friday excludes two unpriced calls. Select a day for details."
      : "Select a day, then open an agent to see its models.";
    showDay(week.find(item => item.input.checked), byValue);
  }

  metric.addEventListener("change", draw);
  days.addEventListener("change", draw);
  draw();
  document.querySelector("#fallback").hidden = true;
  document.querySelector("#explorer").hidden = false;
  metric.hidden = false;
}

if (typeof sampleReport !== "undefined" && sampleReport.rows.length) {
  showWeek(sampleReport);
} else {
  document.querySelector("#fallback").textContent =
    "The sample data is missing. Reopen the page with sample.js beside it, or run the command below.";
}
