(function () {
  var body = document.body;
  if (!body) return;

  var state = body.getAttribute("data-state") || "";
  var auto = body.getAttribute("data-auto") === "1";
  var pairing = body.getAttribute("data-pairing") || "";

  // Preserve scroll across state-change reloads, or focus a newly issued pairing code.
  try {
    var prevPairing = sessionStorage.getItem("matrica_pairing") || "";
    var savedScroll = sessionStorage.getItem("matrica_scroll");
    if (pairing && pairing !== prevPairing) {
      sessionStorage.setItem("matrica_pairing", pairing);
      sessionStorage.removeItem("matrica_scroll");
      var card = document.getElementById("pairing-section");
      if (card && card.scrollIntoView) {
        card.scrollIntoView({ behavior: "instant", block: "center" });
      }
    } else {
      if (!pairing) {
        sessionStorage.removeItem("matrica_pairing");
      }
      if (savedScroll !== null) {
        sessionStorage.removeItem("matrica_scroll");
        var y = parseInt(savedScroll, 10);
        if (!isNaN(y) && y > 0) {
          window.scrollTo(0, y);
        }
      }
    }
  } catch (_) {}

  // Progressive copy button for the pairing code.
  var copyBtn = document.getElementById("copy-pairing-btn");
  if (copyBtn && pairing && navigator.clipboard && navigator.clipboard.writeText) {
    copyBtn.hidden = false;
    copyBtn.addEventListener("click", function () {
      navigator.clipboard.writeText(pairing).then(function () {
        copyBtn.textContent = "کپی شد";
        window.setTimeout(function () {
          copyBtn.textContent = "کپی کد تطبیق";
        }, 1800);
      }).catch(function () {});
    });
  }

  if (!auto) return;

  // Poll lightweight /state endpoint and reload ONLY when visible state changes.
  var stopped = false;
  var delay = 500;
  function poll() {
    if (stopped) return;
    fetch("./state", { cache: "no-store", credentials: "same-origin" })
      .then(function (resp) {
        if (!resp.ok) return null;
        return resp.json();
      })
      .then(function (data) {
        if (!data || stopped) return;
        if (data.v && data.v !== state) {
          stopped = true;
          try {
            sessionStorage.setItem("matrica_scroll", String(window.scrollY || 0));
          } catch (_) {}
          window.location.replace(window.location.href);
          return;
        }
        if (!data.auto) {
          stopped = true;
          return;
        }
        delay = 1500;
        window.setTimeout(poll, delay);
      })
      .catch(function () {
        if (!stopped) {
          window.setTimeout(poll, 2000);
        }
      });
  }

  window.setTimeout(poll, delay);
})();
