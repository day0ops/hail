import { MutationObserver, onlineManager } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createQueryClient } from "./query";

describe("createQueryClient", () => {
  afterEach(() => onlineManager.setOnline(true));

  it("runs queries and mutations while the browser reports offline", async () => {
    onlineManager.setOnline(false);
    const client = createQueryClient();
    const queryFn = vi.fn().mockResolvedValue("read");
    const mutationFn = vi.fn().mockResolvedValue("written");

    void client.fetchQuery({ queryKey: ["q"], queryFn });
    void new MutationObserver(client, { mutationFn }).mutate(undefined);

    await vi.waitFor(() => {
      expect(queryFn).toHaveBeenCalledOnce();
      expect(mutationFn).toHaveBeenCalledOnce();
    });
  });
});
