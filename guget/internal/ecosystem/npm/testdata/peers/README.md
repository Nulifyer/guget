Output of `npm install --package-lock-only --ignore-scripts --no-audit --no-fund`
(npm 11.21.3, Node.js 26.14.0, Linux), captured on 2026-12-06 from a copy of a
React client whose package.json had react moved from ^18.2.0 to ^19.3.1, as `a`
writes it, with @tanstack/react-query 5.24.1 and react-dom 18.2.0 still asking
for react 18 as a peer (`npm-11.21.3-overriding.txt`), and from the same client
with only axios moved (`npm-11.21.3-clean.txt`). npm exited 0 both times.
