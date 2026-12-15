import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import { JoinQrPanel } from "./JoinQrPanel";

const LOCALHOST_WARNING = "Phones can't reach localhost. Use an HTTPS hostname for audience join.";

function renderPanel(props: Partial<Parameters<typeof JoinQrPanel>[0]> = {}) {
  const onRotate = vi.fn(() => Promise.resolve());
  render(
    <JoinQrPanel
      code="J9SGRJ"
      joinUrl="https://hail.example.com/join?code=J9SGRJ"
      guests={12}
      cap={100}
      onRotate={onRotate}
      {...props}
    />,
  );
  return { onRotate };
}

describe("JoinQrPanel", () => {
  it("renders the QR as an svg in the browser, with the code, link and guest count", () => {
    renderPanel();

    const qr = screen.getByRole("img", { name: "QR code for https://hail.example.com/join?code=J9SGRJ" });
    expect(qr.tagName.toLowerCase()).toBe("svg");
    expect(qr.querySelector("path")?.getAttribute("d")).toMatch(/^M\d/);
    expect(screen.getByText("J9SGRJ")).toBeInTheDocument();
    expect(screen.getByText("https://hail.example.com/join?code=J9SGRJ")).toBeInTheDocument();
    expect(screen.getByText("12 of 100 joined")).toBeInTheDocument();
    expect(screen.queryByText(LOCALHOST_WARNING)).not.toBeInTheDocument();
  });

  it("draws a different QR for a different link", () => {
    renderPanel();
    const first = screen.getByRole("img").querySelector("path")?.getAttribute("d");
    renderPanel({ joinUrl: "https://hail.example.com/join?code=K7PQ2M", code: "K7PQ2M" });
    const second = screen.getAllByRole("img")[1]!.querySelector("path")?.getAttribute("d");

    expect(second).not.toBe(first);
  });

  it("warns that phones can't reach a localhost link", () => {
    renderPanel({ joinUrl: "http://localhost:8080/join?code=J9SGRJ" });

    expect(screen.getByText(LOCALHOST_WARNING)).toBeInTheDocument();
  });

  it("rotates the code, busy until it finishes", async () => {
    let finish!: () => void;
    const onRotate = vi.fn(() => new Promise<void>((r) => (finish = r)));
    renderPanel({ onRotate });

    await userEvent.click(screen.getByRole("button", { name: "Rotate code" }));

    expect(onRotate).toHaveBeenCalledOnce();
    expect(screen.getByRole("button", { name: "Rotating" })).toHaveAttribute("aria-busy", "true");
    finish();
    expect(await screen.findByRole("button", { name: "Rotate code" })).toBeEnabled();
  });

  it("says so when the rotate fails", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    renderPanel({ onRotate: vi.fn(() => Promise.reject(new Error("boom"))) });

    await userEvent.click(screen.getByRole("button", { name: "Rotate code" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("We couldn't rotate the code. Try again.");
  });
});
