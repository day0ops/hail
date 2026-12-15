// Full page loads, in one place so tests can observe them (jsdom cannot navigate).

/** Loads a same-origin path as a fresh page, resetting all in-memory state. */
export function navigateTo(path: string): void {
  window.location.assign(path);
}

/** Reloads the current page. */
export function reloadPage(): void {
  window.location.reload();
}
