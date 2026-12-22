// JS panel AwanPlod: konfirmasi tindakan destruktif, lebar progress
// bar awal, dan polling ringan dashboard. Dimuat di semua halaman
// (layout), tiap bagian hanya jalan bila elemennya ada.
(function () {
  // Form destruktif (putuskan tautan, batalkan tugas, hapus operator)
  // membawa data-confirm: klik tak sengaja tidak langsung mengeksekusi.
  document.querySelectorAll("form[data-confirm]").forEach(function (form) {
    form.addEventListener("submit", function (event) {
      if (!window.confirm(form.getAttribute("data-confirm"))) {
        event.preventDefault();
      }
    });
  });

  // Menu aktif mengikuti pathname, tepat satu: prefix terpanjang
  // yang cocok menang ("/" hanya persis, /tugas/123 menyalakan
  // Tugas Baru). Berlaku sidebar panel dan nav halaman publik.
  (function () {
    var path = window.location.pathname;
    var best = null;
    document.querySelectorAll("a[data-nav]").forEach(function (link) {
      var prefix = link.getAttribute("data-nav");
      var cocok = prefix === "/" ? path === "/" : path === prefix || path.indexOf(prefix + "/") === 0;
      if (cocok && (!best || prefix.length > best.getAttribute("data-nav").length)) {
        best = link;
      }
    });
    if (best) {
      best.classList.add("active");
      best.setAttribute("aria-current", "page");
    }
  })();

  // Toggle lihat kata sandi.
  document.querySelectorAll("[data-password-toggle]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var input = btn.closest(".password-wrap").querySelector("input");
      var show = input.type === "password";
      input.type = show ? "text" : "password";
      btn.textContent = show ? "Sembunyi" : "Lihat";
      btn.setAttribute("aria-pressed", show ? "true" : "false");
      input.focus();
    });
  });

  // Tombol salin (Redirect URI): clipboard API, fallback pilih teks.
  document.querySelectorAll("[data-copy-target]").forEach(function (btn) {
    btn.addEventListener("click", function () {
      var input = document.getElementById(btn.getAttribute("data-copy-target"));
      if (!input) return;
      function done() {
        btn.textContent = "Tersalin";
        window.setTimeout(function () { btn.textContent = "Salin"; }, 2000);
      }
      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(input.value).then(done, function () {
          input.select();
          document.execCommand("copy");
          done();
        });
      } else {
        input.select();
        document.execCommand("copy");
        done();
      }
    });
  });

  // Penghitung karakter (judul video maks 100).
  document.querySelectorAll("[data-char-count]").forEach(function (counter) {
    var input = document.getElementById(counter.getAttribute("data-char-count"));
    if (!input) return;
    function update() {
      counter.textContent = input.value.length + "/" + (input.maxLength > 0 ? input.maxLength : 100);
    }
    input.addEventListener("input", update);
    update();
  });

  // Tab menu multi-pekerjaan: panel aktif dari hash #tab=..., panah
  // kiri/kanan berpindah, error field membuka tab-nya. Tanpa JS
  // semua panel tampil (tablist disembunyikan CSS).
  document.querySelectorAll("[data-tabs]").forEach(function (root) {
    var tabs = Array.prototype.slice.call(root.querySelectorAll('[role="tab"]'));
    var panels = Array.prototype.slice.call(root.querySelectorAll("[data-tabpanel]"));
    if (!tabs.length || tabs.length !== panels.length) return;
    root.classList.add("tabs-ready");
    function activate(name, focus) {
      var found = false;
      tabs.forEach(function (tab, i) {
        var on = tab.getAttribute("data-tab") === name;
        if (on) found = true;
        tab.setAttribute("aria-selected", on ? "true" : "false");
        tab.tabIndex = on ? 0 : -1;
        panels[i].hidden = !on;
        if (on && focus) tab.focus();
        if (on) tab.scrollIntoView({ block: "nearest", inline: "nearest" });
      });
      return found;
    }
    function fromHash() {
      var m = /#tab=([a-z0-9-]+)/.exec(window.location.hash);
      return m ? m[1] : null;
    }
    // Error validasi server tidak boleh tersembunyi di tab lain:
    // tandai jumlahnya di tab dan buka tab error pertama.
    var firstError = null;
    panels.forEach(function (panel, i) {
      var n = panel.querySelectorAll(".field-error").length;
      if (n) {
        var badge = document.createElement("span");
        badge.className = "tab-error-count";
        badge.textContent = n;
        badge.setAttribute("aria-label", n + " isian perlu diperbaiki");
        tabs[i].appendChild(badge);
        if (!firstError) firstError = tabs[i].getAttribute("data-tab");
      }
    });
    if (!activate(fromHash() || firstError || tabs[0].getAttribute("data-tab"))) {
      activate(firstError || tabs[0].getAttribute("data-tab"));
    }
    tabs.forEach(function (tab, i) {
      tab.addEventListener("click", function () {
        var name = tab.getAttribute("data-tab");
        activate(name);
        history.pushState(null, "", "#tab=" + name);
      });
      tab.addEventListener("keydown", function (event) {
        var j = null;
        if (event.key === "ArrowRight") j = (i + 1) % tabs.length;
        if (event.key === "ArrowLeft") j = (i - 1 + tabs.length) % tabs.length;
        if (event.key === "Home") j = 0;
        if (event.key === "End") j = tabs.length - 1;
        if (j === null) return;
        event.preventDefault();
        var name = tabs[j].getAttribute("data-tab");
        activate(name, true);
        history.pushState(null, "", "#tab=" + name);
      });
    });
    window.addEventListener("hashchange", function () {
      var name = fromHash();
      if (name) activate(name);
    });
    // Form ber-tab (Tugas Baru): field wajib di panel tersembunyi
    // membuat validasi bawaan browser macet diam-diam. Ambil alih:
    // buka panel field tidak valid pertama, baru laporkan.
    var form = root.closest("form");
    if (form) {
      form.noValidate = true;
      form.addEventListener("submit", function (event) {
        var bad = form.querySelector(":invalid");
        if (!bad) return;
        event.preventDefault();
        var panel = bad.closest("[data-tabpanel]");
        if (panel) activate(panel.getAttribute("data-tabpanel"));
        bad.focus();
        bad.reportValidity();
      });
    }
  });

  // Lebar progress bar awal dari data-progress. Inline style tidak
  // dipakai karena CSP style-src 'self' memblokirnya; CSSOM dari JS
  // ini diizinkan.
  document.querySelectorAll("[data-progress]").forEach(function (bar) {
    bar.style.width = bar.getAttribute("data-progress") + "%";
  });

  // Polling dashboard: perbarui status/progress tugas tanpa memuat
  // ulang halaman. Bila jumlah tugas berubah (tugas baru dari sesi
  // lain), muat ulang agar barisnya ikut tampil.
  var list = document.getElementById("task-list");
  if (!list) return;

  function update(tasks) {
    var rows = list.querySelectorAll("[data-task-id]");
    if (rows.length !== tasks.length) {
      window.location.reload();
      return;
    }
    tasks.forEach(function (task) {
      var row = list.querySelector('[data-task-id="' + task.id + '"]');
      if (!row) {
        window.location.reload();
        return;
      }
      var status = row.querySelector('[data-field="status"]');
      if (status) {
        status.textContent = task.status_label;
        status.className = "badge " + task.status_class;
      }
      var progress = row.querySelector('[data-field="progress"]');
      if (progress) progress.textContent = task.progress_percent + "%";
      var bar = row.querySelector('[data-field="progress-bar"]');
      if (bar) bar.style.width = task.progress_percent + "%";
      var wrap = row.querySelector('[data-field="progress-bar-wrap"]');
      if (wrap) wrap.setAttribute("aria-valuenow", task.progress_percent);
      // Bar hanya dirender selagi 0-100; mulai/berhenti jalan butuh
      // baris baru.
      if ((task.progress_percent > 0 && task.progress_percent < 100) !== !!wrap) {
        window.location.reload();
        return;
      }
      var error = row.querySelector('[data-field="error"]');
      if (error && task.error_message) error.textContent = task.error_message;
      // Error lama yang sudah dibersihkan server (mis. tugas diulangi)
      // ikut hilang dari baris, tidak menunggu muat ulang.
      if (error && !task.error_message) error.remove();
      // Elemen error/link Studio yang baru muncul butuh baris baru.
      if ((task.error_message && !error) ||
          (task.studio_url && !row.querySelector('[data-field="studio"]'))) {
        window.location.reload();
      }
    });
  }

  function poll() {
    fetch("/api/tugas" + window.location.search, { headers: { Accept: "application/json" } })
      .then(function (resp) {
        if (!resp.ok) throw new Error(resp.status);
        return resp.json();
      })
      .then(function (data) {
        update(data.tasks || []);
      })
      .catch(function () {
        // Gangguan sesaat: coba lagi pada interval berikutnya.
      });
  }

  window.setInterval(poll, 10000);
})();
