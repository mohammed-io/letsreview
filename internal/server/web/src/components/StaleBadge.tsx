import { stalenessReasonText, type Staleness } from "../lib/feedback";
import { Chip, Tip } from "../ui/kit";

/**
 * 'Stale' chip with the reason on hover — shown when the active session's
 * review output no longer matches the project's live state (diff changed
 * or a newer review superseded it). The verdict comes from the same
 * server-side staleness computation the MCP agent sees.
 */
export function StaleBadge({ staleness }: { staleness: Staleness }) {
  return (
    <Tip label={stalenessReasonText(staleness)}>
      <Chip tone="orange">Stale</Chip>
    </Tip>
  );
}
