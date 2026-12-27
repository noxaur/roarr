import { toast } from "sonner";

interface Entry {
  id: string | number;
  label: string;
  undo: () => void | Promise<boolean>;
}

const stack: Entry[] = [];

/** Records a reversible change and shows a toast with an Undo button. */
export function done(label: string, undo: Entry["undo"]) {
  const id = toast.success(label, {
    action: {
      label: "Undo",
      onClick: () => {
        const i = stack.indexOf(entry);
        if (i < 0) return;
        stack.splice(i, 1);
        entry.undo();
      },
    },
  });
  const entry = { id, label, undo };
  stack.push(entry);
  if (stack.length > 30) toast.dismiss(stack.shift()!.id);
}

export async function undoLast() {
  const e = stack.pop();
  if (!e) {
    toast("Nothing to undo");
    return;
  }
  toast.dismiss(e.id);
  if ((await e.undo()) !== false) toast(`Undid: ${e.label}`);
}
