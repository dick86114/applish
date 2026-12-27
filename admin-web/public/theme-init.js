(function () {
  try {
    var mode = window.localStorage.getItem('dist-admin-theme');
    if (mode === 'light' || mode === 'dark') {
      document.documentElement.setAttribute('data-theme', mode);
    }
  } catch (e) {
    /* localStorage may be unavailable (private mode); default to system */
  }
})();
