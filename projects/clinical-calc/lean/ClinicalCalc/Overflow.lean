import ClinicalCalc.LocalAnaesthetic

namespace ClinicalCalc.LocalAnaesthetic.Overflow
open Rational

/-- Symmetric safe subset of i128. This also makes checked negation safe. -/
def limit : Nat := 2^127 - 1
def Fits (z : Int) := z.natAbs ≤ limit

theorem signed_range (z : Int) :
    Fits z ↔ -170141183460469231731687303715884105728 < z ∧
      z < 170141183460469231731687303715884105728 := by
  unfold Fits limit
  omega

structure Bound (x : Rat) (n d : Nat) : Prop where
  num : x.num.natAbs ≤ n
  den : x.den ≤ d

variable {a b : Rat} {n d m e : Nat}

theorem reduce (z : Int) (hd : d ≠ 0) :
    Bound (mkRat z d) z.natAbs d ∧ (mkRat z d).den ∣ d := by
  obtain ⟨k, hk, hnum, hden⟩ := Rat.normalize_num_den' z d hd
  rw [Rat.normalize_eq_mkRat] at hnum hden
  refine ⟨⟨?_, Nat.le_of_dvd (Nat.pos_of_ne_zero hd) ⟨k, hden⟩⟩, k, hden⟩
  have h := congrArg Int.natAbs hnum
  rw [Int.natAbs_mul, Int.natAbs_natCast] at h
  exact Nat.le_trans (Nat.le_mul_of_pos_right _ (Nat.pos_of_ne_zero hk)) (Nat.le_of_eq h.symm)

theorem Bound.weaken (ha : Bound a n d) (hn : n ≤ m) (hd : d ≤ e) :
    Bound a m e := ⟨Nat.le_trans ha.num hn, Nat.le_trans ha.den hd⟩

theorem Bound.mul (ha : Bound a n d) (hb : Bound b m e) :
    Bound (a * b) (n*m) (d*e) := by
  rw [Rat.mul_def']
  apply (reduce _ (Nat.mul_ne_zero a.den_nz b.den_nz)).1.weaken
  · rw [Int.natAbs_mul]; exact Nat.mul_le_mul ha.num hb.num
  · exact Nat.mul_le_mul ha.den hb.den

theorem Bound.inv (ha : Bound a n d) (hp : 0 < n) : Bound a⁻¹ d n := by
  constructor
  · rw [Rat.num_inv, Int.natAbs_mul, Int.natAbs_sign, Int.natAbs_natCast]
    split <;> simp [ha.den]
  · rw [Rat.den_inv]
    split
    · exact hp
    · exact ha.num

theorem Bound.neg (ha : Bound a n d) : Bound (-a) n d := by
  constructor
  · rw [Rat.neg_num, Int.natAbs_neg]; exact ha.num
  · rw [Rat.neg_den]; exact ha.den

theorem Bound.add (ha : Bound a n d) (hb : Bound b m e) :
    Bound (a + b) (n*e + m*d) (d*e) := by
  rw [Rat.add_def']
  apply (reduce _ (Nat.mul_ne_zero a.den_nz b.den_nz)).1.weaken
  · apply Nat.le_trans (Int.natAbs_add_le _ _)
    simp only [Int.natAbs_mul, Int.natAbs_natCast]
    exact Nat.add_le_add (Nat.mul_le_mul ha.num hb.den) (Nat.mul_le_mul hb.num ha.den)
  · exact Nat.mul_le_mul ha.den hb.den

/-- The two calls to Rational::new in mul cross the denominators first. -/
def MulSafe (a b : Rat) : Prop :=
  let l := mkRat a.num b.den
  let r := mkRat b.num a.den
  Fits (l.num * r.num) ∧ Fits (↑l.den * ↑r.den)

theorem mul_safe (ha : Bound a n d) (hb : Bound b m e)
    (hn : n*m ≤ limit) (hd : e*d ≤ limit) : MulSafe a b := by
  have l := (reduce a.num b.den_nz).1
  have r := (reduce b.num a.den_nz).1
  simp only [MulSafe, Fits, Int.natAbs_mul, Int.natAbs_natCast]
  exact ⟨Nat.le_trans (Nat.mul_le_mul (Nat.le_trans l.num ha.num) (Nat.le_trans r.num hb.num)) hn,
         Nat.le_trans (Nat.mul_le_mul (Nat.le_trans l.den hb.den) (Nat.le_trans r.den ha.den)) hd⟩

/-- All three checked products and the checked sum in Rational::add. -/
def AddSafe (a b : Rat) : Prop :=
  let g := Nat.gcd a.den b.den
  let left : Int := ↑(b.den / g)
  let right : Int := ↑(a.den / g)
  Fits (a.num * left) ∧ Fits (b.num * right) ∧ Fits (↑a.den * left) ∧
    Fits (a.num * left + b.num * right)

theorem add_safe (ha : Bound a n d) (hb : Bound b m e)
    (hn : n*e + m*d ≤ limit) (hd : d*e ≤ limit) : AddSafe a b := by
  let g := Nat.gcd a.den b.den
  have hl := Nat.le_trans (Nat.div_le_self b.den g) hb.den
  have hr := Nat.le_trans (Nat.div_le_self a.den g) ha.den
  have h₁ := Nat.mul_le_mul ha.num hl
  have h₂ := Nat.mul_le_mul hb.num hr
  refine ⟨?_, ?_, ?_, Nat.le_trans (Int.natAbs_add_le _ _) ?_⟩ <;>
    simp only [Fits, Int.natAbs_mul, Int.natAbs_natCast]
  · exact Nat.le_trans h₁ (Nat.le_trans (Nat.le_add_right _ _) hn)
  · exact Nat.le_trans h₂ (Nat.le_trans (Nat.le_add_left _ _) hn)
  · exact Nat.le_trans (Nat.mul_le_mul ha.den hl) hd
  · exact Nat.le_trans (Nat.add_le_add h₁ h₂) hn

def Valid (x : Dose) : Prop :=
  ∃ v : Nat, 1 ≤ v ∧ v ≤ 999999999999999 ∧ x.ml = micro v

/-- Each formulary rate in units of 1/168. -/
def units : Strength → Nat
  | .l1 => 560
  | .l2 => 1120
  | .a1 => 240
  | .a2 => 480
  | .b100 => 84
  | .b125 => 105
  | .b250 => 210
  | .b500 => 420
  | .r200 => 112

theorem units_eq (s : Strength) :
    mgPerMl s / s.drug.maxMgPerKg = (units s : Rat) / 168 := by
  cases s <;> decide +kernel

theorem common_share (w v : Nat) (s : Strength) :
    doseFraction (micro w) ⟨s, micro v⟩ = mkRat ↑(v * units s) (168*w) := by
  change micro v * mgPerMl s / (micro w * s.drug.maxMgPerKg) = _
  have h := units_eq s
  simp only [micro, Rat.mkRat_eq_div, Rat.intCast_natCast, Rat.natCast_mul,
    Rat.natCast_ofNat, Rat.div_def, Rat.inv_mul_rev, Rat.inv_inv] at h ⊢
  grind

theorem common_sum (w : Nat) (ds : List Dose) (valid : ∀ x ∈ ds, Valid x) :
    ∃ k : Nat, k ≤ ds.length * 1120000000000000000 ∧
      usedFraction (micro w) ds = mkRat ↑k (168*w) := by
  induction ds with
  | nil => exact ⟨0, Nat.le_refl _, (Rat.zero_mkRat _).symm⟩
  | cons x xs ih =>
    obtain ⟨k, hk, hs⟩ := ih (fun y hy => valid y (List.mem_cons_of_mem _ hy))
    obtain ⟨v, _, hv, he⟩ := valid x (by simp)
    obtain ⟨s, ml⟩ := x
    change ml = _ at he
    subst ml
    refine ⟨v * units s + k, ?_, ?_⟩
    · have h := Nat.mul_le_mul hv (show units s ≤ 1120 by cases s <;> decide)
      rw [List.length_cons]
      omega
    · have hc : usedFraction (micro w) (⟨s, micro v⟩ :: xs) =
          doseFraction (micro w) ⟨s, micro v⟩ + usedFraction (micro w) xs := by
        simp [usedFraction, sum_eq]
      rw [hc, hs, common_share]
      simp only [Rat.mkRat_eq_div, Rat.intCast_natCast, Rat.natCast_add, Rat.div_def, Rat.add_mul]

/-- A common denominator for every prefix bounds the next addition even
    before division by the common factor. -/
def ShareBound (w : Nat) (q : Rat) : Prop :=
  q.den ∣ 168*w ∧ Bound q 112000000000000000000 20160000000

variable {w : Nat} {ds : List Dose}

theorem share_bound (hw : 5000000 ≤ w) (hw' : w ≤ 120000000)
    (valid : ∀ x ∈ ds, Valid x) (hlen : ds.length ≤ 100) :
    ShareBound w (usedFraction (micro w) ds) := by
  obtain ⟨k, hk, hs⟩ := common_sum w ds valid
  rw [hs]
  have h := reduce (↑k) (show 168*w ≠ 0 by omega)
  exact ⟨h.2, h.1.weaken (by omega) (by omega)⟩

theorem single_bound (hw : 5000000 ≤ w) (hw' : w ≤ 120000000)
    {x : Dose} (valid : Valid x) : ShareBound w (doseFraction (micro w) x) := by
  have h := share_bound (ds := [x]) hw hw' (by simpa) (by simp)
  simpa [usedFraction, sum_eq, Rat.add_zero] using h

def PercentSafe (q : Rat) : Prop :=
  MulSafe q 100 ∧ Fits ((q * 100).num * 100) ∧ Fits (q.num * 100 * 100)

theorem percent_safe (ha : Bound a n d) (hn : n*100*100 ≤ limit) (hd : d ≤ limit) :
    PercentSafe a := by
  have hh : Bound 100 100 1 := ⟨by decide, by decide⟩
  refine ⟨mul_safe ha hh (by omega) (by omega), ?_, ?_⟩
  · have h := (ha.mul hh).num
    simp only [Fits, Int.natAbs_mul]
    exact Nat.le_trans (Nat.mul_le_mul_right 100 h) hn
  · simp only [Fits, Int.natAbs_mul]
    exact Nat.le_trans (Nat.mul_le_mul_right 100 (Nat.mul_le_mul_right 100 ha.num)) hn

def DoseSafe (weight : Rat) (x : Dose) : Prop :=
  MulSafe x.ml (mgPerMl x.strength) ∧
  MulSafe weight x.strength.drug.maxMgPerKg ∧
  MulSafe (doseMg x) (maxMg weight x.strength.drug)⁻¹ ∧
  PercentSafe (doseFraction weight x)

theorem weight_bound (hw' : w ≤ 120000000) : Bound (micro w) 120000000 1000000 :=
  (reduce ↑w (by decide : 1000000 ≠ 0)).1.weaken hw' (Nat.le_refl _)

theorem mg_bound (s : Strength) : Bound (mgPerMl s) 20 4 := by
  cases s <;> constructor <;> decide +kernel

theorem rate_bound (d : Drug) : Bound d.maxMgPerKg 7 1 := by
  cases d <;> constructor <;> decide +kernel

theorem dose_safe (hw : 5000000 ≤ w) (hw' : w ≤ 120000000)
    {x : Dose} (valid : Valid x) : DoseSafe (micro w) x := by
  have hv : Bound x.ml 999999999999999 1000000 := by
    obtain ⟨v, _, hv, he⟩ := valid
    rw [he]
    exact (reduce ↑v (by decide : 1000000 ≠ 0)).1.weaken hv (Nat.le_refl _)
  have hm := mg_bound x.strength
  have hr := rate_bound x.strength.drug
  have ha := weight_bound hw'
  exact ⟨mul_safe hv hm (by decide) (by decide), mul_safe ha hr (by decide) (by decide),
    mul_safe (hv.mul hm) ((ha.mul hr).inv (by decide)) (by decide) (by decide),
    percent_safe (single_bound hw hw' valid).2 (by decide) (by decide)⟩

def FoldSafe (w : Nat) (ds : List Dose) : Prop :=
  (∀ pre, pre <+: ds → ShareBound w (usedFraction (micro w) pre)) ∧
  ∀ pre x tail, ds = pre ++ x :: tail →
    AddSafe (usedFraction (micro w) pre) (doseFraction (micro w) x)

theorem fold_safe (hw : 5000000 ≤ w) (hw' : w ≤ 120000000)
    (valid : ∀ x ∈ ds, Valid x) (hlen : ds.length ≤ 100) : FoldSafe w ds := by
  have hp : ∀ pre, pre <+: ds → ShareBound w (usedFraction (micro w) pre) :=
    fun _ h => share_bound hw hw' (fun x hx => valid x (h.subset hx)) (Nat.le_trans h.length_le hlen)
  refine ⟨hp, ?_⟩
  intro pre x tail he
  have ha := hp pre ⟨x :: tail, he.symm⟩
  have hb := single_bound hw hw' (valid x (by rw [he]; simp))
  exact add_safe ha.2 hb.2 (by decide) (by decide)

def OutputSafe (weight : Rat) (ds : List Dose) (s : Strength) : Prop :=
  let r := remainingFraction weight ds
  let mg := maxMg weight s.drug
  let ml := maxMl weight s
  MulSafe s.percent 10 ∧ MulSafe weight s.drug.maxMgPerKg ∧
  MulSafe mg (mgPerMl s)⁻¹ ∧ MulSafe ml r ∧ MulSafe mg r ∧
  Fits (mg.num * 100) ∧ Fits ((mg * r).num * 100) ∧
  Fits (ml.num * 100) ∧ Fits ((remainingMl weight ds s).num * 100)

theorem scale_safe (ha : Bound a n d) (hn : n*100 ≤ limit) : Fits (a.num * 100) := by
  rw [Fits, Int.natAbs_mul]
  exact Nat.le_trans (Nat.mul_le_mul_right 100 ha.num) hn

def RestBound (q : Rat) := Bound q 112000000020160000000 20160000000

theorem rest_bound (hu : ShareBound w (usedFraction (micro w) ds)) :
    RestBound (remainingFraction (micro w) ds) := by
  rw [remainingFraction, Rat.max_def]
  split
  · constructor <;> decide
  · rw [Rat.sub_eq_add_neg]
    exact (show Bound 1 1 1 from ⟨by decide, by decide⟩).add hu.2.neg

theorem output_safe (hw' : w ≤ 120000000) (hr : RestBound (remainingFraction (micro w) ds))
    (s : Strength) : OutputSafe (micro w) ds s := by
  have hc : Bound s.percent 2 10 := by cases s <;> constructor <;> decide +kernel
  have ha := weight_bound hw'
  have hb := rate_bound s.drug
  have hm := ha.mul hb
  have hi := (mg_bound s).inv (by decide)
  have hl : Bound (maxMl (micro w) s) 3360000000 20000000 := by
    rw [maxMl, Rat.div_def]
    exact hm.mul hi
  unfold RestBound at hr
  exact ⟨mul_safe hc (show Bound 10 10 1 from ⟨by decide, by decide⟩) (by decide) (by decide),
    mul_safe ha hb (by decide) (by decide), mul_safe hm hi (by decide) (by decide),
    mul_safe hl hr (by decide) (by decide), mul_safe hm hr (by decide) (by decide),
    scale_safe hm (by decide), scale_safe (hm.mul hr) (by decide),
    scale_safe hl (by decide), scale_safe (hl.mul hr) (by decide)⟩

end ClinicalCalc.LocalAnaesthetic.Overflow
