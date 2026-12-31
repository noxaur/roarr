import { toast, type Action } from "sonner";
import { expect, it, vi } from "vitest";
import { done, undoLast } from "./undo";

vi.mock("sonner", () => ({ toast: Object.assign(vi.fn(), { success: vi.fn(), dismiss: vi.fn() }) }));

it("consumes each action once even when an older toast is clicked first", async () => {
  const first = vi.fn();
  const last = vi.fn();
  const success = vi.mocked(toast.success).mockReturnValueOnce(1).mockReturnValueOnce(2);
  done("First", first);
  done("Last", last);
  const [older, newer] = success.mock.calls.map(([, opts]) => opts?.action as Action);
  const click = {} as React.MouseEvent<HTMLButtonElement>;
  older.onClick(click);
  expect(first).toHaveBeenCalledOnce();
  expect(last).not.toHaveBeenCalled();
  await undoLast();
  expect(toast.dismiss).toHaveBeenCalledWith(2);
  expect(toast).toHaveBeenCalledWith("Undid: Last");
  newer.onClick(click);
  await undoLast();
  expect(last).toHaveBeenCalledOnce();
  expect(first).toHaveBeenCalledOnce();
  expect(toast).toHaveBeenLastCalledWith("Nothing to undo");
});

it("does not announce success when the server refuses an undo", async () => {
  const undo = vi.fn(async () => false);
  done("Monitoring", undo);
  await undoLast();
  expect(undo).toHaveBeenCalledOnce();
  expect(toast).not.toHaveBeenCalledWith("Undid: Monitoring");
});
