import {
  useMutation,
  useQueryClient,
  type QueryKey,
} from "@tanstack/react-query";
import { useRef } from "react";
import { useToast } from "@astryxdesign/core/Toast";
import {
  errorMessage,
  isUnconfirmed,
  MAYBE_SAVED,
  SignInError,
  TRY_AGAIN,
} from "../api/client";

interface ActionOptions<TInput, TResult> {
  /** Queries to refetch once the change is saved, or may have been. */
  invalidate?: QueryKey[];
  /** Confirmation toast. Omit when the change is visible on its own. */
  success?: string | ((result: TResult, input: TInput) => string);
  onSuccess?: (result: TResult, input: TInput) => void;
  /**
   * Sending the same input again does no harm: the request carries an id, or
   * it saves nothing that a second one would double. After a lost answer the
   * user can then simply try again.
   */
  repeatable?: boolean;
}

/**
 * A write to the backend: runs it, refetches what it changed, and reports the
 * outcome with a toast. Every button that saves something uses this, so
 * feedback and error wording are the same across the app.
 *
 *   const invite = useAction(invitePlayer, {invalidate: [keys.lobby], success: 'Invited.'});
 *   <Button label="Invite" isLoading={invite.isPending} onClick={() => invite.run({email})} />
 */
export function useAction<TInput, TResult>(
  action: (input: TInput) => Promise<TResult>,
  options: ActionOptions<TInput, TResult> = {},
) {
  const client = useQueryClient();
  const toast = useToast();
  // Keyboard handlers can run twice before React renders isPending.
  const running = useRef(false);
  const refetch = () =>
    Promise.all(
      (options.invalidate ?? []).map((queryKey) =>
        client.invalidateQueries({ queryKey }),
      ),
    );
  const mutation = useMutation({
    mutationFn: action,
    onSuccess: async (result, input) => {
      await refetch();
      const message =
        typeof options.success === "function"
          ? options.success(result, input)
          : options.success;
      if (message) toast({ body: message });
      options.onSuccess?.(result, input);
    },
    onError: (error) => {
      // The sign-in notice already explains an expired session.
      if (error instanceof SignInError) return;
      const unconfirmed = isUnconfirmed(error);
      // The write may have arrived: show what the backend has now.
      if (unconfirmed) void refetch();
      const lost = options.repeatable ? TRY_AGAIN : MAYBE_SAVED;
      toast({ body: unconfirmed ? lost : errorMessage(error), type: "error" });
    },
  });
  return {
    /** Resolves to the result, or undefined when the action failed. */
    run: async (input: TInput): Promise<TResult | undefined> => {
      if (running.current) return undefined;
      running.current = true;
      try {
        return await mutation.mutateAsync(input);
      } catch {
        return undefined;
      } finally {
        running.current = false;
      }
    },
    isPending: mutation.isPending,
  };
}
