import base from './playwright.config.full.ts';

// Go parity uses Chromium only until broader browser parity is deliberately
// requested. Specs, selectors and assertions are unchanged.
export default {
  ...base,
  projects: base.projects.filter(project => project.name.startsWith('chromium-')),
};
