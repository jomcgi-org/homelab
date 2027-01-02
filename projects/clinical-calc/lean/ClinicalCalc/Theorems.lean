import ClinicalCalc.Overflow

namespace ClinicalCalc.LocalAnaesthetic
open Rational

theorem mg_pos (s : Strength) : 0 < mgPerMl s := by cases s <;> decide +kernel
theorem rate_pos (d : Drug) : 0 < d.maxMgPerKg := by cases d <;> decide +kernel

theorem max_pos {w : Rat} (hw : 5 ≤ w) (s : Strength) : 0 < maxMl w s :=
  div_pos (Rat.mul_pos (by grind) (rate_pos _)) (mg_pos s)

theorem used_append (w : Rat) (ds : List Dose) (x : Dose) :
    usedFraction w (ds ++ [x]) = usedFraction w ds + doseFraction w x := by
  simp [usedFraction, sum_eq, List.sum_append, Rat.add_zero]

theorem remaining_nonneg {w : Rat} (hw : 5 ≤ w) (ds : List Dose) (s : Strength) :
    0 ≤ remainingMl w ds s := by
  apply Rat.mul_nonneg (Rat.le_of_lt (max_pos hw s))
  unfold remainingFraction
  grind

theorem at_or_above {w : Rat} {ds : List Dose} (h : 1 ≤ usedFraction w ds) (s : Strength) :
    remainingMl w ds s = 0 ∧ floorHundredths (remainingMl w ds s) = 0 := by
  have zero : remainingFraction w ds = 0 := by unfold remainingFraction; grind
  rw [remainingMl, zero, Rat.mul_zero]
  decide +kernel

theorem fraction_in_ml {w : Rat} (s : Strength) (v : Rat) :
    doseFraction w ⟨s, v⟩ = v / maxMl w s := by
  change v * mgPerMl s / maxMg w s.drug = v / (maxMg w s.drug / mgPerMl s)
  rw [Rat.div_def, Rat.div_def, Rat.div_def, Rat.inv_mul_rev, Rat.inv_inv, Rat.mul_assoc]

theorem conservative_floor_safety {w : Rat} (hw : 5 ≤ w) (ds : List Dose) (s : Strength) :
    let v := remainingMl w ds s
    let shown := floorHundredths v
    (0 ≤ v - shown ∧ v - shown < 1/100) ∧
    (usedFraction w ds ≤ 1 → usedFraction w (ds ++ [⟨s, shown⟩]) ≤ 1) ∧
    (1 ≤ usedFraction w ds → shown = 0) := by
  refine ⟨floor_error _, ?_, fun h => (at_or_above h s).2⟩
  intro h
  rw [used_append, fraction_in_ml, Rat.add_comm, Rat.add_le_iff_le_sub]
  have hp := max_pos hw s
  apply Rat.le_of_mul_le_mul_right _ hp
  rw [Rat.div_mul_cancel (Rat.ne_of_gt hp), Rat.mul_comm (1 - _)]
  have hr : remainingFraction w ds = 1 - usedFraction w ds := by unfold remainingFraction; grind
  rw [← hr]
  exact (Rat.le_iff_sub_nonneg _ _).mpr (floor_error (remainingMl w ds s)).1

theorem exact_conservation {w : Rat} (hw : 5 ≤ w) (ds : List Dose) (s : Strength)
    (h : usedFraction w ds < 1) :
    remainingMl w ds s / maxMl w s = 1 - usedFraction w ds ∧
    maxMl w s * (10 * s.percent) = w * s.drug.maxMgPerKg := by
  constructor
  · rw [remainingMl, Rat.mul_comm, Rat.mul_div_cancel (Rat.ne_of_gt (max_pos hw s))]
    unfold remainingFraction
    grind
  · exact Rat.div_mul_cancel (Rat.ne_of_gt (mg_pos s))

theorem commutativity (w : Rat) {ds es : List Dose} (h : ds.Perm es) :
    usedFraction w ds = usedFraction w es ∧
    remainingFraction w ds = remainingFraction w es ∧
    limitStatus w ds = limitStatus w es ∧
    ∀ s, remainingMl w ds s = remainingMl w es s := by
  have he : usedFraction w ds = usedFraction w es := perm_sum (h.map _)
  simp [remainingMl, remainingFraction, limitStatus, he]

theorem monotonicity (s : Strength) :
    (∀ w₁ w₂ : Rat, w₁ < w₂ → maxMl w₁ s < maxMl w₂ s) ∧
    (∀ (w : Rat) (ds : List Dose) (x : Dose), 5 ≤ w → 0 < x.ml →
      usedFraction w ds < usedFraction w (ds ++ [x]) ∧
      remainingMl w (ds ++ [x]) s ≤ remainingMl w ds s ∧
      (usedFraction w ds < 1 → remainingMl w (ds ++ [x]) s < remainingMl w ds s)) := by
  constructor
  · intro w₁ w₂ h
    unfold maxMl maxMg
    simp only [Rat.div_def]
    exact Rat.mul_lt_mul_of_pos_right (Rat.mul_lt_mul_of_pos_right h (rate_pos _))
      (Rat.inv_pos.mpr (mg_pos _))
  · intro w ds x hw hx
    have hp : 0 < doseFraction w x :=
      div_pos (Rat.mul_pos hx (mg_pos _)) (Rat.mul_pos (by grind) (rate_pos _))
    have hu : usedFraction w ds < usedFraction w (ds ++ [x]) := by rw [used_append]; grind
    refine ⟨hu, Rat.mul_le_mul_of_nonneg_left ?_ (Rat.le_of_lt (max_pos hw s)), fun h =>
      Rat.mul_lt_mul_of_pos_left ?_ (max_pos hw s)⟩ <;> unfold remainingFraction <;> grind

theorem non_negativity {w : Rat} (hw : 5 ≤ w) (ds : List Dose) (s : Strength) :
    let u := usedFraction w ds
    0 ≤ remainingMl w ds s ∧
    (u < 1 ↔ limitStatus w ds = .belowLimit) ∧
    (u = 1 ↔ limitStatus w ds = .atLimit) ∧
    (1 < u ↔ limitStatus w ds = .exceeded) ∧
    (1 ≤ u ↔ maxDoseReached w ds = true) ∧
    (1 < u ↔ maxDoseExceeded w ds = true) ∧
    (1 ≤ u → remainingMl w ds s = 0 ∧ floorHundredths (remainingMl w ds s) = 0) := by
  refine ⟨remaining_nonneg hw ds s, ?_, ?_, ?_, by simp [maxDoseReached],
    by simp [maxDoseExceeded], fun h => at_or_above h s⟩ <;>
    simp only [limitStatus, compare] <;> grind

theorem dose_removal (w : Rat) (ds : List Dose) (x : Dose) (i : Nat) (hi : i ≤ ds.length) :
    let inserted := ds.insertIdx i x
    inserted.eraseIdx i = ds ∧ calculate w (inserted.eraseIdx i) = calculate w ds ∧
    usedFraction w inserted - doseFraction w x = usedFraction w ds := by
  dsimp only
  rw [List.eraseIdx_insertIdx_self, (commutativity w (List.perm_insertIdx x ds hi)).1]
  simp [usedFraction, sum_eq, Rat.add_comm, Rat.add_sub_cancel]

theorem weight_domain (w : Rat) (ds : List Dose) (hlen : ds.length ≤ 100)
    (valid : ∀ x ∈ ds, 0 < x.ml) :
    (calculate w ds).isOk = true ↔ 5 ≤ w ∧ w ≤ 120 := by
  have ok : ds.length ≤ maxPriorDoses ∧ ∀ x ∈ ds, 0 < x.ml := ⟨hlen, valid⟩
  unfold calculate minWeightKg maxWeightKg
  rw [ite_eq_left ok]
  split <;> simp_all [Except.isOk, Except.toBool] <;> grind

theorem zero_float_exactness :
    (∀ n : Nat, 0 < n → (n : Rat) * (1 / n) = 1) ∧
    (1/10 + 2/10 : Rat) = 3/10 ∧
    (∀ k : Nat, (micro k * 1000000).floor.toNat = k) := by
  refine ⟨?_, by decide +kernel, ?_⟩
  · intro n hn
    rw [Rat.mul_comm, Rat.div_mul_cancel (Rat.ne_of_gt (Rat.natCast_pos.mpr hn))]
  · intro k
    simp only [micro, Rat.mkRat_eq_div, Rat.intCast_natCast, Rat.natCast_ofNat]
    rw [Rat.div_mul_cancel (by decide +kernel), ← Rat.intCast_natCast, Rat.floor_intCast, Int.toNat_natCast]

open Overflow

/-- Quantify over the decimal input domain, independent of which histories the
    executable tests cover. FoldSafe includes every prefix, including the empty one. -/
theorem i128_overflow_freedom (w : Nat) (ds : List Dose)
    (hw : 5000000 ≤ w) (hw' : w ≤ 120000000)
    (hlen : ds.length ≤ 100) (valid : ∀ x ∈ ds, Valid x) :
    let weight := micro w
    let used := usedFraction weight ds
    let rest := remainingFraction weight ds
    (∀ x ∈ ds, DoseSafe weight x) ∧ FoldSafe w ds ∧
    Fits (-used.num) ∧ AddSafe 1 (-used) ∧ RestBound rest ∧
    PercentSafe used ∧ PercentSafe rest ∧ ∀ s, OutputSafe weight ds s := by
  have hu := share_bound hw hw' valid hlen
  have hr := rest_bound hu
  refine ⟨fun x hx => dose_safe hw hw' (valid x hx), fold_safe hw hw' valid hlen,
    ?_, add_safe (show Bound 1 1 1 from ⟨by decide, by decide⟩) hu.2.neg (by decide) (by decide),
    hr, percent_safe hu.2 (by decide) (by decide),
    percent_safe hr (by decide) (by decide), output_safe hw' hr⟩
  rw [Fits, Int.natAbs_neg]
  exact Nat.le_trans hu.2.num (by decide)

end ClinicalCalc.LocalAnaesthetic
