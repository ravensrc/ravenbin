// Loaded synchronously in <head> so the page never flashes the wrong theme.
(() => {
  const root = document.documentElement;
  let theme;
  try { theme = localStorage.getItem("ravenbin-theme"); } catch {}
  root.dataset.theme = theme || (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");

  document.addEventListener("click", (e) => {
    if (!e.target.closest('[data-action="theme"]')) return;
    root.dataset.theme = root.dataset.theme === "dark" ? "light" : "dark";
    try { localStorage.setItem("ravenbin-theme", root.dataset.theme); } catch {}
  });

  // Clipboard API needs HTTPS or localhost; fall back for plain-HTTP hosts.
  window.copyText = async (text) => {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      const area = document.createElement("textarea");
      const previous = document.activeElement;
      area.className = "clipboard";
      area.value = text;
      document.body.append(area);
      try {
        area.select();
        return document.execCommand("copy");
      } catch {
        return false;
      } finally {
        area.remove();
        previous?.focus({ preventScroll: true });
      }
    }
  };

  window.flash = (button, label) => {
    const before = button.dataset.label || button.textContent;
    button.dataset.label = before;
    button.textContent = label;
    setTimeout(() => { button.textContent = before; }, 1200);
  };
})();
