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
