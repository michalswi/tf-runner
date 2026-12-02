"use strict";
(() => {
  const key = "tf-wrapper-theme";
  const modes = ["auto", "light", "dark"];
  const read = () => {
    try {
      const value = localStorage.getItem(key);
      return modes.includes(value) ? value : "auto";
    } catch {
      return "auto";
    }
  };
  const apply = (mode) => {
    if (mode === "auto") document.documentElement.removeAttribute("data-theme");
    else document.documentElement.setAttribute("data-theme", mode);
  };
  let mode = read();
  apply(mode);
  document.addEventListener("DOMContentLoaded", () => {
    const button = document.getElementById("theme-toggle");
    const render = () => {
      const label = mode[0].toUpperCase() + mode.slice(1);
      button.textContent = "Theme: " + label;
      button.setAttribute("aria-label", "Color theme: " + mode + ". Activate to switch.");
    };
    button.addEventListener("click", () => {
      mode = modes[(modes.indexOf(mode) + 1) % modes.length];
      apply(mode);
      try {
        localStorage.setItem(key, mode);
      } catch {
        // Theme still applies for this page load when storage is unavailable.
      }
      render();
    });
    render();
  });
})();
