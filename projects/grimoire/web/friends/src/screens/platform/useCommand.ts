import {
  platformKeys,
  sendCommand,
  type Command,
  type CommandResult,
} from "../../api/platform";
import { useAction } from "../../app/useAction";
import { useRequestId } from "../../app/useRequestId";

const SAVED: Partial<Record<Command["action"], string>> = {
  bootstrap: "Operator identity imported.",
  issue: "Invitation prepared. Manage it to show the signup link.",
  revoke_invitation: "Invitation revoked.",
  grant: "Permission granted.",
  revoke_grant: "Permission revoked.",
};

/** Sends account changes. A retry keeps its request id, so it counts once. */
export function useCommand(
  onSuccess?: (result: CommandResult, command: Command) => void,
) {
  const request = useRequestId();
  return useAction(
    async (command: Command) => {
      const result = await sendCommand({
        ...command,
        // The backend shows a new link once. Each reissue makes another link.
        request_id:
          command.action === "reissue"
            ? crypto.randomUUID()
            : request.idFor(command),
      });
      request.settle(command);
      return result;
    },
    {
      repeatable: true,
      invalidate: [platformKeys.all],
      success: (_result, command) =>
        command.action === "set_active"
          ? command.active
            ? "Platform account enabled."
            : "Platform access disabled."
          : (SAVED[command.action] ?? ""),
      onSuccess,
    },
  );
}
