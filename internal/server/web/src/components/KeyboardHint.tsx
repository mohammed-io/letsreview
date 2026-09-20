import { Kbd } from "../ui/kit";
import { IconKeyboard } from "../ui/icons";

export default function KeyboardHint() {
  return (
    <div className="fixed bottom-3 right-3 z-50 flex items-center gap-1.5 rounded-lg border border-ink-600 bg-ink-800 px-2 py-1.5 text-txt-faint">
      <IconKeyboard size={14} />
      <Kbd>⌘</Kbd>
      <Kbd>K</Kbd>
    </div>
  );
}
