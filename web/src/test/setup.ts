import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterEach, vi } from "vitest";

// jsdom does not implement scrolling: the router scrolls on navigation, the scenario rail to an expanded card.
window.scrollTo = vi.fn();
Element.prototype.scrollIntoView = vi.fn();

// jsdom has <dialog> but not its modal behaviour. This covers what the app
// relies on: focus moves in and back out, and Escape asks to cancel.
HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) {
  const opener = document.activeElement as HTMLElement | null;
  const onKey = (e: KeyboardEvent) => {
    if (e.key === "Escape" && this.dispatchEvent(new Event("cancel", { cancelable: true }))) this.close();
  };
  document.addEventListener("keydown", onKey);
  this.open = true;
  this.querySelector<HTMLElement>("button:not(:disabled), a[href], input, [tabindex]")?.focus();
  this.close = () => {
    document.removeEventListener("keydown", onKey);
    this.open = false;
    opener?.focus();
    queueMicrotask(() => this.dispatchEvent(new Event("close")));
  };
};

afterEach(() => {
  cleanup();
  localStorage.clear();
  delete document.documentElement.dataset.theme;
});
