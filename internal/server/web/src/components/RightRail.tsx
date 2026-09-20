import { IconBtn } from "../ui/kit";
import {
  IconArrowUpRight,
  IconBot,
  IconClock,
  IconCode,
  IconComment,
  IconGitMerge,
  IconPanel,
} from "../ui/icons";

export default function RightRail() {
  return (
    <div className="flex w-11 shrink-0 flex-col items-center gap-1 border-l border-ink-700 bg-ink-950 py-2">
      <IconBtn label="Toggle details">
        <IconPanel />
      </IconBtn>
      <IconBtn label="Open in new">
        <IconArrowUpRight />
      </IconBtn>
      <div className="my-1 h-px w-6 bg-ink-700" />
      <IconBtn label="Review history">
        <IconClock />
      </IconBtn>
      <IconBtn label="View file">
        <IconCode />
      </IconBtn>
      <IconBtn label="Comments">
        <IconComment />
      </IconBtn>
      <IconBtn label="Merge activity">
        <IconGitMerge />
      </IconBtn>
      <IconBtn label="AI actions">
        <IconBot />
      </IconBtn>
    </div>
  );
}
