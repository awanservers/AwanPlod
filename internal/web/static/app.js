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

  // Menu sidebar aktif mengikuti pathname: "/" hanya persis,
  // lainnya awalan (mis. /tugas/123 menyalakan Tugas Baru).
  document.querySelectorAll(".side-nav a[data-nav]").forEach(function (link) {
    var prefix = link.getAttribute("data-nav");
    var path = window.location.pathname;
    if (prefix === "/" ? path === "/" : path.indexOf(prefix) === 0) {
      link.classList.add("active");
      link.setAttribute("aria-current", "page");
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
