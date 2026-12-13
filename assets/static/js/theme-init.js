// Apply the theme before loading CSS to avoid a flash of the wrong appearance.
(function () {
  let saved;
  try { saved = localStorage.getItem('mj-theme'); } catch (error) { }
  const preferred = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
  const theme = saved === 'light' || saved === 'dark' ? saved : preferred;
  document.documentElement.setAttribute('data-theme', theme);
  const meta = document.querySelector && document.querySelector('meta[name="color-scheme"]');
  if (meta) meta.setAttribute('content', theme);
})();
