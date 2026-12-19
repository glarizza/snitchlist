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

  // The "What is this?" box: remember whether it was expanded before an
  // htmx swap replaced #game, and re-expand it after — so the expanded
  // synopsis is never an accidental wrong-answer cue (playtest), and a
  // player who opened it keeps it open across guesses.
  var aboutWasOpen = false;
  document.addEventListener("htmx:beforeSwap", function (e) {
    if (e.detail.target && e.detail.target.id === "game") {
      var about = document.getElementById("about");
      aboutWasOpen = !!(about && about.innerHTML.trim().length > 0);
    }
  });
  document.addEventListener("htmx:afterSwap", function (e) {
    if (e.detail.target && e.detail.target.id === "game" && aboutWasOpen) {
      var btn = document.querySelector("#game .about-btn");
      if (btn) btn.click(); // htmx re-fetches the synopsis into #about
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

  // Custom-Game setup card: toggle between the mode menu and the setup form.
  // Event delegation (not getElementById at load) because app.js runs in <head>
  // before the body is parsed (CSP keeps this external).
  document.addEventListener("click", function (e) {
    var t = e.target;
    if (!t || !t.closest) return;
    if (t.closest("#custom-open")) {
      var menu = document.getElementById("mode-menu");
      var setup = document.getElementById("custom-setup");
      if (menu) menu.hidden = true;
      if (setup) setup.hidden = false;
    } else if (t.closest("#custom-back")) {
      var menu2 = document.getElementById("mode-menu");
      var setup2 = document.getElementById("custom-setup");
      if (setup2) setup2.hidden = true;
      if (menu2) menu2.hidden = false;
    }
  });
})();