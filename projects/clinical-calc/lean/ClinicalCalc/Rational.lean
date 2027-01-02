import Std

namespace ClinicalCalc

/-- Core Rat stores an Int numerator and a coprime, nonzero Nat denominator. -/
abbrev Rational := Rat

namespace Rational

instance : Ord Rat where
  compare a b := if a < b then .lt else if a = b then .eq else .gt

abbrev add (a b : Rat) := a + b
abbrev sub (a b : Rat) := a - b
abbrev mul (a b : Rat) := a * b
abbrev div (a b : Rat) := a / b
def sum (xs : List Rat) := xs.foldl (· + ·) 0

theorem sum_eq (xs : List Rat) : sum xs = xs.sum := List.sum_eq_foldl.symm

theorem perm_sum {xs ys : List Rat} (h : xs.Perm ys) : sum xs = sum ys := by
  rw [sum_eq, sum_eq]
  induction h with
  | nil => rfl
  | cons _ _ ih => simp [ih]
  | swap => simp [Rat.add_left_comm]
  | trans _ _ ih₁ ih₂ => exact ih₁.trans ih₂

theorem div_pos {x y : Rat} (hx : 0 < x) (hy : 0 < y) : 0 < x / y := by
  rw [Rat.div_def]
  exact Rat.mul_pos hx (Rat.inv_pos.mpr hy)

def micro (k : Nat) : Rat := mkRat k 1000000

/-- The two directed rounding operations apply to nonnegative clinical values. -/
def floorHundredths (x : Rat) : Rat := ((x * 100).floor : Rat) / 100
def ceilHundredths (x : Rat) : Rat := ((x * 100).ceil : Rat) / 100

theorem floor_error (x : Rat) :
    0 ≤ x - floorHundredths x ∧ x - floorHundredths x < 1 / 100 := by
  have upper := Rat.floor_le (x * 100)
  have lower := Rat.lt_floor_add_one (x * 100)
  rw [Rat.intCast_add, Rat.intCast_one] at lower
  unfold floorHundredths
  grind

def toFractionString (x : Rat) : String := s!"{x.num}/{x.den}"

private def formatCents (c : Int) : String :=
  let n := c.natAbs
  let pad := if n % 100 < 10 then "0" else ""
  let sign := if c < 0 then "-" else ""
  s!"{sign}{n / 100}.{pad}{n % 100}"

def floorHundredthsString (x : Rat) := formatCents (x * 100).floor
def ceilHundredthsString (x : Rat) := formatCents (x * 100).ceil

end Rational
end ClinicalCalc
