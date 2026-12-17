// Runs before first paint so a stored mode never flashes the other one.
// A classic same-origin file because the server's CSP allows no inline script.
(function () {
  try {
    var mode = window.localStorage.getItem("channel-manager.mode");
    if (mode === "light" || mode === "dark") document.documentElement.dataset.mode = mode;
  } catch (e) {
    /* storage blocked: the OS preference decides */
  }
})();
