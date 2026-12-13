// app.js — the only client-side JavaScript. Kept external so the CSP can
// drop 'unsafe-inline' from script-src (security hardening pass, M6).
(function () {
  "use strict";

  // htmx: attach the CSRF token from the page's meta tag to every request.
  document.addEventListener("htmx:configRequest", function (e) {
    var meta = document.querySelector("meta[name=csrf-token]");
    if (meta) {
      e.detail.headers["X-CSRF-Token"] = meta.content;
    }
  });

  // Once a question lands in #game, the start menu's Play card is retired
  // (playtest feedback: it lingered above the choices).
  document.addEventListener("htmx:afterSwap", function (e) {
    if (e.detail.target && e.detail.target.id === "game") {
      var card = document.getElementById("start-card");
      if (card && card.parentNode) card.parentNode.removeChild(card);
    }
  });

  // Destructive forms ask for confirmation via data-confirm instead of an
  // inline onsubmit attribute (CSP-friendly).
  document.addEventListener("submit", function (e) {
    var msg = e.target.getAttribute && e.target.getAttribute("data-confirm");
    if (msg && !window.confirm(msg)) {
      e.preventDefault();
    }
  });
})();