(function () {
  const root = document.documentElement;
  const toggle = document.querySelector('[data-theme-toggle]');
  const colorSchemeMeta = document.querySelector('meta[name="color-scheme"]');
  let messages = {};
  try {
    messages = JSON.parse(document.body.dataset.messages || '{}');
  } catch (error) {
    messages = {};
  }

  function t(key) {
    return messages[key] || key;
  }

  const media = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)');
  let explicit = false;

  function systemTheme() {
    return media && media.matches ? 'dark' : 'light';
  }

  function applyTheme(theme) {
    root.setAttribute('data-theme', theme);
    if (colorSchemeMeta) {
      colorSchemeMeta.setAttribute('content', theme);
    }
    if (toggle) {
      const isDark = theme === 'dark';
      toggle.setAttribute('aria-label', isDark ? t('theme.switchToLight') : t('theme.switchToDark'));
      toggle.setAttribute('aria-pressed', String(isDark));
      toggle.title = isDark ? t('theme.switchToLight') : t('theme.switchToDark');
    }
  }

  function syncThemeFromStorage(savedTheme) {
    if (savedTheme === 'light' || savedTheme === 'dark') {
      explicit = true;
      applyTheme(savedTheme);
      return;
    }
    explicit = false;
    applyTheme(systemTheme());
  }

  function syncInitialTheme() {
    let savedTheme = null;
    try {
      savedTheme = localStorage.getItem('mj-theme');
    } catch (e) { }
    syncThemeFromStorage(savedTheme);
  }

  syncInitialTheme();
  if (media && media.addEventListener) {
    media.addEventListener('change', () => {
      if (!explicit) applyTheme(systemTheme());
    });
  }

  if (window.addEventListener) {
    window.addEventListener('storage', (event) => {
      if (!event || (event.key !== null && event.key !== 'mj-theme')) return;
      syncThemeFromStorage(event.newValue);
    });
  }

  if (toggle) {
    toggle.addEventListener('click', function () {
      const nextTheme = root.getAttribute('data-theme') === 'dark' ? 'light' : 'dark';
      if (nextTheme === systemTheme()) {
        explicit = false;
        applyTheme(nextTheme);
        try { localStorage.removeItem('mj-theme'); } catch (error) { }
        return;
      }
      explicit = true;
      applyTheme(nextTheme);
      try { localStorage.setItem('mj-theme', nextTheme); } catch (error) { }
    });
  }
})();
