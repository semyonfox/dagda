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

const windows = [...document.querySelectorAll(".terminal pre, .command pre, .line")];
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
