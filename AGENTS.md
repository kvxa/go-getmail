# Project Guidelines

## Git Commit Convention

- All commit messages must follow Conventional Commits: `<type>[optional scope]: <description>` (ASCII colon followed by a single space, with Simplified Chinese descriptions by default).
- Allowed `<type>` prefixes: `feat`, `fix`, `docs`, `refactor`, `perf`, `test`, `ci`, `build`, `chore`. Mark breaking changes with `!` before `:` or a `BREAKING CHANGE:` footer.
- Do not run `git commit` or `git push` unless explicitly instructed by the user.

## Documentation Convention

- Keep `README.md` (Simplified Chinese) and `README.en.md` (English) synchronized when user-facing behavior or configuration changes.
- Write Chinese documentation concisely and directly without defensive disclaimers; write English documentation in plain English following ASD-STE100 Plain style.
