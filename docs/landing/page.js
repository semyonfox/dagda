const total = document.querySelector(".total");
const when = document.querySelector(".when");
const worth = document.querySelector(".worth");
const whole = [total, when, worth].map((line) => line.textContent);

for (const group of document.querySelectorAll(".pot [role=slider]")) {
  const marks = [...group.querySelectorAll("path")];
  const clear = () => {
    for (const mark of marks) mark.classList.remove("on");
    [total, when, worth].forEach((line, i) => { line.textContent = whole[i]; });
  };
  const show = (index) => {
    clear();
    const { n, at } = marks[index].dataset;
    marks[index].classList.add("on");
    group.setAttribute("aria-valuenow", index);
    group.setAttribute("aria-valuetext", `${n} tokens ${at}`);
    total.textContent = n;
    when.textContent = "tokens";
    worth.textContent = at;
  };
  const point = (event) => {
    const box = group.querySelector(".hit").getBoundingClientRect();
    const first = marks[0].getBoundingClientRect();
    const last = marks.at(-1).getBoundingClientRect();
    const start = first.x + first.width / 2;
    const step = (last.x + last.width / 2 - start) / (marks.length - 1);
    if (event.clientY >= box.top) show(Math.max(0, Math.min(marks.length - 1, Math.round((event.clientX - start) / step))));
  };
  group.addEventListener("pointermove", point);
  group.addEventListener("pointerdown", point);
  group.addEventListener("pointerleave", (event) => { if (event.pointerType === "mouse") clear(); });
  group.addEventListener("focus", () => { if (group.matches(":focus-visible")) show(Number(group.getAttribute("aria-valuenow"))); });
  group.addEventListener("blur", clear);
  group.addEventListener("keydown", (event) => {
    const now = Number(group.getAttribute("aria-valuenow"));
    const next = { ArrowRight: now + 1, ArrowUp: now + 1, ArrowLeft: now - 1, ArrowDown: now - 1, Home: 0, End: marks.length - 1 }[event.key];
    if (next === undefined) return;
    event.preventDefault();
    show(Math.max(0, Math.min(marks.length - 1, next)));
  });
}

const ask = document.querySelector(".ask");
const list = ask.querySelector(".tabs");
const tabs = [...list.children];
const panels = tabs.map((tab) => document.querySelector(tab.hash));
const pick = (index, focus) => {
  tabs.forEach((tab, i) => {
    tab.setAttribute("aria-selected", i === index);
    tab.tabIndex = i === index ? 0 : -1;
    panels[i].classList.toggle("shown", i === index);
  });
  if (focus) tabs[index].focus();
};
list.setAttribute("role", "tablist");
list.setAttribute("aria-labelledby", "ask-title");
tabs.forEach((tab, i) => {
  tab.id = `ask-${panels[i].id}`;
  tab.setAttribute("role", "tab");
  tab.setAttribute("aria-controls", panels[i].id);
  panels[i].setAttribute("role", "tabpanel");
  panels[i].setAttribute("aria-labelledby", tab.id);
  tab.addEventListener("click", (event) => { event.preventDefault(); pick(i); });
  tab.addEventListener("keydown", (event) => {
    const next = { ArrowDown: i + 1, ArrowRight: i + 1, ArrowUp: i - 1, ArrowLeft: i - 1, Home: 0, End: tabs.length - 1, " ": i }[event.key];
    if (next === undefined) return;
    event.preventDefault();
    pick((next + tabs.length) % tabs.length, true);
  });
});
ask.classList.add("live");
pick(Math.max(0, panels.findIndex((panel) => `#${panel.id}` === location.hash)));

const windows = [...document.querySelectorAll(".terminal pre")];
const reach = () => {
  for (const pre of windows) {
    if (pre.scrollWidth > pre.clientWidth) pre.tabIndex = 0;
    else pre.removeAttribute("tabindex");
  }
};
for (const pre of windows) {
  pre.addEventListener("pointerdown", () => pre.classList.add("clicked"));
  pre.addEventListener("blur", () => pre.classList.remove("clicked"));
}
addEventListener("resize", reach);
document.fonts.ready.then(reach);

const status = document.querySelector("[role=status]");
for (const button of document.querySelectorAll(".command button")) {
  const code = button.parentElement.querySelector("code");
  button.hidden = false;
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(code.textContent);
      button.textContent = "Copied";
      status.textContent = "Copied. Paste it into your terminal.";
      setTimeout(() => { button.textContent = "Copy"; }, 2000);
    } catch {
      getSelection().selectAllChildren(code);
      status.textContent = "The browser blocked copying. The command is selected, so copy it from there.";
    }
  });
}
