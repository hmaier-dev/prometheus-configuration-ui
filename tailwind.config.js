/** @type {import('tailwindcss').Config} */
module.exports = {
  content: ['./web/**/*.html', './web/*.js', './auth.go'],
  theme: { extend: { colors: { prom: { DEFAULT: '#e6522c', dark: '#c43f1c' } } } },
};
