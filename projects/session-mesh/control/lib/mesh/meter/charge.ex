defmodule Mesh.Meter.Charge do
  @moduledoc """
  Charges the part of a cost above its reservation. The ledger accepts no spend
  above a grant, so the rest needs a reservation of its own. The journal keeps
  the charge until the ledger has taken it, and each step is safe to repeat:

      reserve -> journal the reservation -> register the attempt -> settle

  The attempt has the ID of the charge claim. A new claim replaces the old one
  only while the ledger cannot have counted the old one.
  """
  alias Mesh.Metrics
  alias Mesh.Meter.{ChargeToken, Ledger, Outbox}

  @ttl_s 3_600
  # A reservation must not start with a token that is about to expire.
  @margin_s 60

  @doc "The follow-up charge for one attempt of admit_attempt/2."
  def new(attempt, units) do
    claims =
      attempt
      |> Map.take(
        ~w(tenant_id subjects session_id actor_uid activation_id request_id trace_id)a
      )
      |> Map.merge(%{
        workload_asserted: false,
        limits: [%{unit_kind: attempt.unit_kind, max_units: units}]
      })

    basis = %{model: attempt.model}
    source = attempt[:credential_source]

    %{
      charge_id: Ledger.derived_id({:charge, attempt.attempt_id}),
      unit_kind: attempt.unit_kind,
      units: units,
      cost_basis: if(source, do: Map.put(basis, :credential_source, source), else: basis),
      claims: renew(claims),
      reservation_id: nil,
      fencing_epoch: nil
    }
  end

  defp renew(claims),
    do: Map.merge(claims, %{jti: Ledger.random_id(), exp: System.system_time(:second) + @ttl_s})

  @doc "Takes the steps that are left. After an error the charge stays in the journal."
  @spec run(map(), map()) :: :ok | {:error, atom()}
  def run(ctx, charge) do
    with {:ok, charge} <- reserve(ctx, usable(ctx, charge)) do
      registered = settle(ctx, charge, registration(charge))

      # A lost reply can hide a registration. Only the final settlement tells
      # whether the ledger still accepts this reservation.
      if registered in [:ok, {:error, :fenced}] or refused?(registered) do
        finish(ctx, charge, registered, settle(ctx, charge, final(charge)))
      else
        registered
      end
    end
  end

  defp finish(ctx, charge, _, done) when done in [:ok, {:error, :fenced}] do
    :ok = Outbox.delete_charge(charge.charge_id, ctx.outbox)
    labels = %{unit_kind: charge.unit_kind}
    Metrics.inc(:session_mesh_meter_units_spent_total, labels, charge.units, ctx.metrics)
  end

  defp finish(ctx, charge, registered, error) do
    if refused?(error) and registered != :ok do
      # The ledger has no attempt of this reservation, and frees it itself.
      put(ctx, %{charge | reservation_id: nil, claims: renew(charge.claims)})
    end

    error
  end

  defp refused?({:error, reason}),
    do: reason in [:invalid_settlement, :not_found, :conflict]

  defp refused?(_), do: false

  defp usable(ctx, %{reservation_id: nil, claims: %{exp: exp}} = charge) do
    if exp - @margin_s <= System.system_time(:second),
      do: put(ctx, %{charge | claims: renew(charge.claims)}),
      else: charge
  end

  defp usable(_, charge), do: charge

  defp put(ctx, charge) do
    :ok = Outbox.put_charge(charge, ctx.outbox)
    charge
  end

  defp reserve(_, %{reservation_id: id} = charge) when not is_nil(id), do: {:ok, charge}

  defp reserve(ctx, %{claims: claims, units: units} = charge) do
    params = %{
      # The same request after a lost reply returns the same reservation.
      request_id: claims.jti,
      holder_id: ctx.holder,
      subjects: claims.subjects,
      jti: claims.jti,
      jti_cap: units,
      unit_kind: charge.unit_kind,
      cost_basis: charge.cost_basis,
      min_units: units,
      requested_units: units,
      request_hash: charge.charge_id,
      bucket_pct: ctx.bucket_pct,
      ttl_seconds: @ttl_s,
      # The caller can have ended, or its next call can hold its only slot.
      incurred: true
    }

    with {:ok, token} <- ChargeToken.mint(claims, ctx.token_opts),
         {:ok, grant} <- Ledger.rpc(ctx, :reserve, params, token) do
      if grant.granted_units >= units do
        reservation = Map.take(grant, [:reservation_id, :fencing_epoch])
        {:ok, put(ctx, Map.merge(charge, reservation))}
      else
        {:error, :insufficient_funds}
      end
    else
      {:error, :conflict} = error ->
        put(ctx, %{charge | claims: renew(claims)})
        error

      error ->
        error
    end
  end

  defp registration(%{claims: %{jti: id}, units: units} = charge) do
    Map.merge(settlement(charge), %{
      settle_seq: 1,
      spent_units: 0,
      usage_events: [],
      unresolved_attempt_ids: [id],
      unresolved_worst_case_units: %{id => units},
      final: false
    })
  end

  defp final(%{claims: claims, units: units} = charge) do
    # The first settlement already carries the token counts of the call.
    event =
      claims
      |> Map.take(~w(subjects session_id trace_id actor_uid activation_id)a)
      |> Map.merge(%{
        usage_event_id: claims.jti,
        attempt_id: claims.jti,
        tokens: %{model: charge.cost_basis.model}
      })

    Map.merge(settlement(charge), %{
      settle_seq: 2,
      spent_units: units,
      usage_events: [event],
      unresolved_attempt_ids: [],
      unresolved_worst_case_units: %{},
      final: true
    })
  end

  defp settlement(charge) do
    %{
      reservation_id: charge.reservation_id,
      fencing_epoch: charge.fencing_epoch,
      authorized_through_units: charge.units
    }
  end

  defp settle(ctx, _, request) do
    with {:ok, _} <- Ledger.rpc(ctx, :settle, request), do: :ok
  end
end
