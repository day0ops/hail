import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { StrictMode, useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { Dialog } from "./Dialog";

function Opener() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)}>Open</button>
      {open && (
        <Dialog label="Settings" onClose={() => setOpen(false)}>
          <button>Inside</button>
        </Dialog>
      )}
    </>
  );
}

describe("Dialog", () => {
  it("opens as a modal, moves focus in, and Escape closes it and returns focus", async () => {
    const showModal = vi.spyOn(HTMLDialogElement.prototype, "showModal");
    render(
      <StrictMode>
        <Opener />
      </StrictMode>,
    );
    const opener = screen.getByRole("button", { name: "Open" });
    await userEvent.click(opener);

    expect(screen.getByRole("dialog", { name: "Settings" })).toBeInTheDocument();
    expect(showModal).toHaveBeenCalled();
    expect(screen.getByRole("button", { name: "Inside" })).toHaveFocus();

    await userEvent.keyboard("{Escape}");

    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(opener).toHaveFocus();
  });

  it("closes on a click on the backdrop but not on its content", async () => {
    render(<Opener />);
    await userEvent.click(screen.getByRole("button", { name: "Open" }));

    await userEvent.click(screen.getByRole("button", { name: "Inside" }));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    // The backdrop has no element of its own: its clicks land on the dialog.
    fireEvent.click(screen.getByRole("dialog"));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("stays open on Escape when its owner declines to close it", async () => {
    const onClose = vi.fn();
    render(
      <Dialog label="Resetting" onClose={onClose}>
        <p>Working</p>
      </Dialog>,
    );

    await userEvent.keyboard("{Escape}");

    expect(onClose).toHaveBeenCalledOnce();
    expect(screen.getByRole("dialog", { name: "Resetting" })).toBeInTheDocument();

    // Chrome closes it on a repeated Escape without asking.
    await act(async () => screen.getByRole<HTMLDialogElement>("dialog").close());
    expect(screen.getByRole<HTMLDialogElement>("dialog", { name: "Resetting" }).open).toBe(true);
  });
});
