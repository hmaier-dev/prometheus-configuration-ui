/** @type {import('tailwindcss').Config} */
module.exports = {
  content: ['./web/templates/*.html', './*.go'],
  theme: { extend: { colors: { prom: { DEFAULT: '#e6522c', dark: '#c43f1c' } } } },
};
