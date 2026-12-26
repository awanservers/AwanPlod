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


  // Filter bar otomatis: memilih dropdown langsung menerapkan,
  // kotak cari menerapkan sesudah berhenti mengetik. Tanpa tombol.
  document.querySelectorAll("form.filter-bar").forEach(function (form) {
    form.querySelectorAll("select").forEach(function (sel) {
      sel.addEventListener("change", function () { form.requestSubmit(); });
    });
    var cari = form.querySelector('input[type="text"]');
    if (cari) {
      var timer = null;
      cari.addEventListener("input", function () {
        window.clearTimeout(timer);
        timer = window.setTimeout(function () { form.requestSubmit(); }, 600);
      });
    }
  });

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

  // Counter batas YouTube: judul 100 karakter (rune), deskripsi
  // 5000 byte UTF-8, tag total 500 (pemisah antar tag 1, tag
  // ber-spasi +2 tanda kutip, dobel dibuang seperti server).
  function runeLen(text) { return Array.from(text).length; }
  function tagTotal(raw) {
    var seen = {}, tags = [];
    raw.split(",").forEach(function (part) {
      var tag = part.trim();
      if (!tag || seen[tag.toLowerCase()]) return;
      seen[tag.toLowerCase()] = true;
      tags.push(tag);
    });
    var total = 0;
    tags.forEach(function (tag) {
      total += runeLen(tag) + (tag.indexOf(" ") >= 0 ? 2 : 0);
    });
    if (tags.length > 1) total += tags.length - 1;
    return total;
  }
  document.querySelectorAll("[data-counter]").forEach(function (counter) {
    var input = document.getElementById(counter.getAttribute("data-counter"));
    if (!input) return;
    var max = parseInt(counter.getAttribute("data-counter-max"), 10);
    var unit = counter.getAttribute("data-counter-unit") || "";
    function update() {
      var n;
      if (input.name === "description") n = new TextEncoder().encode(input.value).length;
      else if (input.name === "tags") n = tagTotal(input.value);
      else n = runeLen(input.value);
      counter.textContent = n + "/" + max + unit;
      counter.classList.toggle("over", n > max);
      counter.classList.toggle("warn", n <= max && n >= max * 0.9);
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
    var wizard = root.hasAttribute("data-wizard");
    var current = 0;
    function activate(name, focus) {
      var found = false;
      tabs.forEach(function (tab, i) {
        var on = tab.getAttribute("data-tab") === name;
        if (on) { found = true; current = i; }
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
    // Wizard Tugas Baru: maju wajib berurutan. Panel sebelum tujuan
    // divalidasi; yang belum lengkap pertama dibuka dengan pesan.
    function field(name) { return root.querySelector('[name="' + name + '"]'); }
    function driveID(raw) {
      raw = (raw || "").trim().replace(/^["']|["']$/g, "");
      if (/^[A-Za-z0-9_-]{20,128}$/.test(raw)) return raw;
      var u;
      try { u = new URL(raw); } catch (e) { return ""; }
      if ((u.protocol !== "https:" && u.protocol !== "http:") || u.username ||
          u.hostname.toLowerCase() !== "drive.google.com") return "";
      var rk = u.searchParams.get("resourcekey");
      if (rk && !/^[A-Za-z0-9_-]{1,128}$/.test(rk)) return "";
      var seg = u.pathname.split("/").filter(Boolean);
      for (var i = 0; i + 2 < seg.length; i++) {
        if (seg[i] === "file" && seg[i + 1] === "d") {
          return /^[A-Za-z0-9_-]{20,128}$/.test(seg[i + 2]) ? seg[i + 2] : "";
        }
      }
      var last = seg[seg.length - 1];
      if (last === "open" || last === "uc" || last === "thumbnail") {
        var id = u.searchParams.get("id") || "";
        return /^[A-Za-z0-9_-]{20,128}$/.test(id) ? id : "";
      }
      return "";
    }
    function panelErrors(i) {
      var errs = [];
      function add(el, msg) { if (el) errs.push([el, msg]); }
      if (!wizard) return errs;
      if (i === 0) {
        var ch = field("channel_id");
        if (ch && !ch.value) add(ch, "Pilih channel YouTube yang terhubung.");
        var vid = field("drive_video"), thumb = field("drive_thumbnail");
        if (vid && !vid.disabled) {
          if (!vid.value.trim()) add(vid, "Link Google Drive video wajib diisi.");
          else if (!driveID(vid.value)) add(vid, "Link video tidak dikenali. Tempel link berbagi Google Drive (drive.google.com/file/d/...) atau ID file-nya.");
        }
        if (thumb && !thumb.disabled && thumb.value.trim()) {
          if (!driveID(thumb.value)) add(thumb, "Link thumbnail tidak dikenali. Tempel link berbagi Google Drive atau ID file-nya, atau kosongkan.");
          else if (vid && driveID(thumb.value) === driveID(vid.value)) add(thumb, "Thumbnail tidak boleh file yang sama dengan video.");
        }
      } else if (i === 1) {
        var title = field("title"), desc = field("description"),
            tags = field("tags"), cat = field("category_id");
        if (title && !title.disabled) {
          if (!title.value.trim()) add(title, "Judul wajib diisi.");
          else if (runeLen(title.value) > 100) add(title, "Judul maksimal 100 karakter.");
          else if (/[<>]/.test(title.value)) add(title, "Judul tidak boleh mengandung karakter < atau >.");
        }
        if (desc && !desc.disabled) {
          if (new TextEncoder().encode(desc.value).length > 5000) add(desc, "Deskripsi maksimal 5000 byte.");
          else if (/[<>]/.test(desc.value)) add(desc, "Deskripsi tidak boleh mengandung karakter < atau >.");
        }
        if (tags && !tags.disabled && tags.value.trim()) {
          var bad = null, seen = {}, list = [];
          tags.value.split(",").forEach(function (part) {
            var tag = part.trim();
            if (!tag || seen[tag.toLowerCase()]) return;
            seen[tag.toLowerCase()] = true; list.push(tag);
            if (!bad && /[<>]/.test(tag)) bad = "Tag tidak boleh mengandung karakter < atau >.";
            if (!bad && runeLen(tag) > 100) bad = "Satu tag maksimal 100 karakter.";
          });
          if (!bad && list.length > 30) bad = "Tag maksimal 30 buah.";
          if (!bad && tagTotal(tags.value) > 500) bad = "Total panjang semua tag terlalu panjang untuk YouTube. Kurangi tag.";
          if (bad) add(tags, bad);
        }
        if (cat && !cat.disabled && !cat.value) add(cat, "Pilih kategori video.");
        var plMode = root.querySelector('[name="playlist_mode"]:checked');
        if (plMode && !plMode.disabled && plMode.value === "existing") {
          var plSel = field("playlist_id");
          if (plSel && !plSel.value) add(plSel, "Pilih playlist yang sudah ada, atau pilih Tanpa playlist.");
        }
        if (plMode && !plMode.disabled && plMode.value === "new") {
          var plName = field("playlist_new_name");
          if (plName && !plName.value.trim()) add(plName, "Nama playlist baru wajib diisi.");
          else if (plName && runeLen(plName.value.trim()) > 150) add(plName, "Nama playlist maksimal 150 karakter.");
          else if (plName && /[<>]/.test(plName.value)) add(plName, "Nama playlist tidak boleh mengandung karakter < atau >.");
        }
      } else if (i === 2) {
        [["made_for_kids", "Pilih deklarasi made for kids: ya atau tidak."],
         ["contains_synthetic", "Pilih deklarasi konten sintetis/AI: ya atau tidak."]].forEach(function (g) {
          var radios = root.querySelectorAll('[name="' + g[0] + '"]');
          if (radios.length && !radios[0].disabled &&
              !root.querySelector('[name="' + g[0] + '"]:checked')) add(radios[0], g[1]);
        });
        var date = field("publish_date"), time = field("publish_time"), zone = field("timezone");
        if (date && !date.disabled) {
          if (!date.value || !time.value) add(!date.value ? date : time, "Tanggal dan jam tayang wajib diisi.");
          else {
            var offset = { WIB: 7, WITA: 8, WIT: 9 }[zone ? zone.value : "WIB"] || 7;
            var when = Date.parse(date.value + "T" + time.value + ":00+0" + offset + ":00");
            if (isNaN(when)) add(date, "Tanggal/jam tayang tidak valid. Periksa lagi tanggal dan jamnya.");
            else if (when < Date.now() + 60 * 60000) add(date, "Jadwal tayang minimal 60 menit dari sekarang, agar unggahan sempat selesai sebelum tayang.");
            else if (when > Date.now() + 2 * 366 * 86400000) add(date, "Jadwal tayang maksimal 2 tahun dari sekarang. Periksa lagi tanggalnya.");
          }
        }
      }
      return errs;
    }
    function showErrors(i) {
      var panel = panels[i];
      panel.querySelectorAll("[data-client-error]").forEach(function (e) { e.remove(); });
      panel.querySelectorAll('[aria-invalid="true"]').forEach(function (e) { e.removeAttribute("aria-invalid"); });
      var errs = panelErrors(i);
      errs.forEach(function (pair) {
        var el = pair[0];
        el.setAttribute("aria-invalid", "true");
        var box = el.closest("label.field, fieldset") || el.parentElement;
        var span = document.createElement("span");
        span.className = "field-error";
        span.setAttribute("data-client-error", "");
        span.textContent = pair[1];
        box.appendChild(span);
      });
      return errs;
    }
    function firstInvalidBefore(target) {
      for (var i = 0; i < target; i++) {
        if (panelErrors(i).length) return i;
      }
      return -1;
    }
    function navigate(target, focusTab, explain) {
      if (wizard && target > current) {
        var bad = firstInvalidBefore(target);
        if (bad >= 0) {
          activate(tabs[bad].getAttribute("data-tab"));
          history.pushState(null, "", "#tab=" + tabs[bad].getAttribute("data-tab"));
          if (explain) {
            var errs = showErrors(bad);
            if (errs.length) errs[0][0].focus();
          }
          return false;
        }
      }
      var name = tabs[target].getAttribute("data-tab");
      activate(name, focusTab);
      history.pushState(null, "", "#tab=" + name);
      return true;
    }
    function focusFirstField(i) {
      var el = panels[i].querySelector("select:not([disabled]), input:not([disabled]):not([type=hidden]), textarea:not([disabled])");
      if (el) el.focus();
    }
    // Error server membuka tab error pertama, mengalahkan hash.
    var startName = firstError || fromHash() || tabs[0].getAttribute("data-tab");
    var startIdx = tabs.findIndex(function (t) { return t.getAttribute("data-tab") === startName; });
    if (startIdx < 0) startIdx = 0;
    if (wizard && !firstError && startIdx > 0) {
      var badStart = firstInvalidBefore(startIdx);
      if (badStart >= 0) startIdx = badStart;
    }
    activate(tabs[startIdx].getAttribute("data-tab"));
    tabs.forEach(function (tab, i) {
      tab.addEventListener("click", function () { navigate(i, false, true); });
      tab.addEventListener("keydown", function (event) {
        var j = null;
        if (event.key === "ArrowRight") j = (i + 1) % tabs.length;
        if (event.key === "ArrowLeft") j = (i - 1 + tabs.length) % tabs.length;
        if (event.key === "Home") j = 0;
        if (event.key === "End") j = tabs.length - 1;
        if (j === null) return;
        event.preventDefault();
        navigate(j, true, true);
      });
    });
    window.addEventListener("hashchange", function () {
      var name = fromHash();
      if (!name) return;
      var idx = tabs.findIndex(function (t) { return t.getAttribute("data-tab") === name; });
      if (idx >= 0 && idx !== current) navigate(idx, false, true);
    });
    if (wizard) {
      root.querySelectorAll("[data-wizard-next]").forEach(function (btn) {
        btn.addEventListener("click", function () {
          var errs = showErrors(current);
          if (errs.length) { errs[0][0].focus(); return; }
          if (navigate(current + 1, false, true)) focusFirstField(current);
        });
      });
      root.querySelectorAll("[data-wizard-back]").forEach(function (btn) {
        btn.addEventListener("click", function () { navigate(current - 1, true, false); });
      });
      root.addEventListener("input", function (event) {
        var box = event.target.closest && event.target.closest("label.field, fieldset");
        if (!box) return;
        box.querySelectorAll("[data-client-error]").forEach(function (e) { e.remove(); });
        event.target.removeAttribute("aria-invalid");
      });
    }
    // Form ber-tab (Tugas Baru): field wajib di panel tersembunyi
    // membuat validasi bawaan browser macet diam-diam. Ambil alih:
    // buka panel field tidak valid pertama, baru laporkan.
    var form = root.closest("form");
    if (form) {
      form.noValidate = true;
      form.addEventListener("submit", function (event) {
        if (wizard) {
          // Submit hanya dari tab akhir: Enter di tab awal mengantar
          // ke langkah berikut / panel belum lengkap pertama.
          for (var i = 0; i < panels.length; i++) {
            if (panelErrors(i).length) {
              event.preventDefault();
              activate(tabs[i].getAttribute("data-tab"));
              history.pushState(null, "", "#tab=" + tabs[i].getAttribute("data-tab"));
              var errs = showErrors(i);
              if (errs.length) errs[0][0].focus();
              return;
            }
          }
          if (current !== panels.length - 1) {
            event.preventDefault();
            if (navigate(current + 1, false, true)) focusFirstField(current);
          }
          return;
        }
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

  // Playlist Tugas Baru: tampilkan bagian sesuai mode, muat daftar
  // playlist channel tujuan (admin: channel terpilih; pengguna:
  // channel terkunci). Gagal muat tidak memblokir: pesan jelas,
  // Tanpa playlist / Buat baru tetap bisa.
  document.querySelectorAll("[data-playlist]").forEach(function (box) {
    var form = box.closest("form");
    var select = box.querySelector('[name="playlist_id"]');
    var note = box.querySelector("[data-playlist-note]");
    var existingBox = box.querySelector("[data-playlist-existing]");
    var newBox = box.querySelector("[data-playlist-new]");
    function mode() {
      var checked = box.querySelector('[name="playlist_mode"]:checked');
      return checked ? checked.value : "";
    }
    function syncMode() {
      existingBox.hidden = mode() !== "existing";
      newBox.hidden = mode() !== "new";
    }
    function channelID() {
      var locked = box.getAttribute("data-locked-channel-id");
      if (locked) return locked;
      var ch = form ? form.querySelector('[name="channel_id"]') : null;
      return ch ? ch.value : "";
    }
    var loadedFor = null;
    function load() {
      var id = channelID();
      if (!id || id === loadedFor) {
        if (!id && note) note.textContent = "Pilih channel tujuan dulu, daftar playlist-nya dimuat di sini.";
        return;
      }
      loadedFor = id;
      var keep = select.getAttribute("data-selected") || select.value;
      if (note) note.textContent = "Memuat daftar playlist...";
      fetch("/api/channel/" + encodeURIComponent(id) + "/playlists", { headers: { Accept: "application/json" } })
        .then(function (resp) {
          return resp.json().then(function (data) {
            if (!resp.ok) throw { serverMessage: data.error };
            return data;
          });
        })
        .then(function (data) {
          select.innerHTML = "";
          var first = document.createElement("option");
          first.value = "";
          first.textContent = data.playlists.length ? "Pilih playlist" : "Belum ada playlist di channel ini";
          select.appendChild(first);
          data.playlists.forEach(function (pl) {
            var opt = document.createElement("option");
            opt.value = pl.id;
            opt.textContent = pl.title + (pl.privacy ? " (" + pl.privacy + ")" : "");
            select.appendChild(opt);
          });
          if (keep) select.value = keep;
          if (note) note.textContent = data.playlists.length
            ? "Playlist dari channel tujuan."
            : "Channel ini belum punya playlist. Buat playlist baru saja.";
        })
        .catch(function (err) {
          loadedFor = null;
          if (note) note.textContent = err.serverMessage ||
            "Daftar playlist tidak bisa diambil dari YouTube. Tugas tetap bisa dibuat tanpa playlist atau dengan playlist baru.";
        });
    }
    box.querySelectorAll('[name="playlist_mode"]').forEach(function (radio) {
      radio.addEventListener("change", function () { syncMode(); load(); });
    });
    if (form) {
      var chSelect = form.querySelector('[name="channel_id"]');
      if (chSelect) chSelect.addEventListener("change", function () {
        select.setAttribute("data-selected", "");
        load();
      });
    }
    syncMode();
    load();
  });

  // Jam sekarang + zona waktu browser. Label Indonesia untuk zona
  // Indonesia, selain itu singkatan/offset dari Intl. Jadwal tugas
  // ditampilkan di zona browser; simpanan tetap UTC.
  var browserTZ = "";
  try { browserTZ = Intl.DateTimeFormat().resolvedOptions().timeZone || ""; } catch (e) { /* abaikan */ }
  var tzLabels = {
    "Asia/Jakarta": "WIB", "Asia/Pontianak": "WIB",
    "Asia/Makassar": "WITA", "Asia/Jayapura": "WIT"
  };
  // Offset zona browser pada tanggal itu, dalam menit dari UTC.
  function tzOffsetMinutes(date) {
    try {
      var parts = {};
      new Intl.DateTimeFormat("en-US", {
        timeZone: browserTZ || undefined, hourCycle: "h23",
        year: "numeric", month: "2-digit", day: "2-digit",
        hour: "2-digit", minute: "2-digit", second: "2-digit"
      }).formatToParts(date).forEach(function (part) { parts[part.type] = part.value; });
      var asUTC = Date.UTC(+parts.year, +parts.month - 1, +parts.day,
        +parts.hour, +parts.minute, +parts.second);
      return Math.round((asUTC - date.getTime()) / 60000);
    } catch (e) { return null; }
  }
  function tzLabel(date) {
    if (tzLabels[browserTZ]) return tzLabels[browserTZ];
    // Panel untuk user Indonesia: zona ber-offset sama dengan
    // WIB/WITA/WIT (mis. Asia/Bangkok UTC+7) memakai label itu,
    // bukan GMT+7 dari Intl.
    var offset = tzOffsetMinutes(date);
    if (offset === 420) return "WIB";
    if (offset === 480) return "WITA";
    if (offset === 540) return "WIT";
    try {
      var parts = new Intl.DateTimeFormat("id-ID", {
        timeZone: browserTZ || undefined, timeZoneName: "short"
      }).formatToParts(date);
      for (var i = 0; i < parts.length; i++) {
        if (parts[i].type === "timeZoneName") return parts[i].value;
      }
    } catch (e) { /* abaikan */ }
    return browserTZ;
  }
  function idParts(date, withWeekday, withSeconds) {
    var opts = {
      timeZone: browserTZ || undefined, hourCycle: "h23",
      day: "numeric", month: "short", year: "numeric",
      hour: "2-digit", minute: "2-digit"
    };
    if (withWeekday) opts.weekday = "long";
    if (withSeconds) opts.second = "2-digit";
    var parts = {};
    new Intl.DateTimeFormat("id-ID", opts).formatToParts(date).forEach(function (part) {
      parts[part.type] = part.value;
    });
    return parts;
  }
  document.querySelectorAll("[data-clock]").forEach(function (el) {
    function tick() {
      var now = new Date();
      var p = idParts(now, true, true);
      el.textContent = p.weekday + ", " + p.day + " " + p.month + " " + p.year +
        " \u00b7 " + p.hour + ":" + p.minute + ":" + p.second + " " + tzLabel(now);
    }
    tick();
    setInterval(tick, 1000);
  });
  document.querySelectorAll("[data-publish-at]").forEach(function (el) {
    if (el.tagName === "FORM") return;
    var date = new Date(el.getAttribute("data-publish-at"));
    if (isNaN(date)) return;
    var p = idParts(date, false, false);
    el.textContent = p.day + " " + p.month + " " + p.year + " " +
      p.hour + ":" + p.minute + " " + tzLabel(date);
  });
  // Jam log ringkas tanpa tahun: "23 Des 00:15 WIB".
  document.querySelectorAll("[data-log-at]").forEach(function (el) {
    var date = new Date(el.getAttribute("data-log-at"));
    if (isNaN(date)) return;
    var p = idParts(date, false, false);
    el.textContent = p.day + " " + p.month + " " + p.hour + ":" + p.minute +
      " " + tzLabel(date);
  });
  // Input jadwal mengikuti zona browser: zona Indonesia memilih
  // WIB/WITA/WIT, zona lain ditambah sebagai pilihan IANA.
  document.querySelectorAll("select[data-browser-tz]").forEach(function (select) {
    if (!browserTZ) return;
    var label = tzLabels[browserTZ] || tzLabel(new Date());
    if (label === "WIB" || label === "WITA" || label === "WIT") {
      select.value = label;
    } else {
      var opt = document.createElement("option");
      opt.value = browserTZ;
      opt.textContent = browserTZ + " (" + tzLabel(new Date()) + ")";
      select.appendChild(opt);
      select.value = browserTZ;
    }
  });
  // Edit jadwal: tanggal+jam diisi ulang dari waktu UTC tersimpan
  // dalam zona browser, makna jadwal tidak berubah.
  document.querySelectorAll("form[data-schedule-edit]").forEach(function (form) {
    var date = new Date(form.getAttribute("data-publish-at"));
    if (isNaN(date)) return;
    var parts = {};
    new Intl.DateTimeFormat("en-CA", {
      timeZone: browserTZ || undefined, hourCycle: "h23",
      year: "numeric", month: "2-digit", day: "2-digit",
      hour: "2-digit", minute: "2-digit"
    }).formatToParts(date).forEach(function (part) { parts[part.type] = part.value; });
    var dateInput = form.querySelector('[name="publish_date"]');
    var timeInput = form.querySelector('[name="publish_time"]');
    if (dateInput) dateInput.value = parts.year + "-" + parts.month + "-" + parts.day;
    if (timeInput) timeInput.value = parts.hour + ":" + parts.minute;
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
