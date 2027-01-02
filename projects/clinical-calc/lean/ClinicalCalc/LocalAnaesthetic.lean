import ClinicalCalc.Rational

namespace ClinicalCalc.LocalAnaesthetic

def minWeightKg : Rat := 5
def maxWeightKg : Rat := 120
def maxPriorDoses := 100

inductive Drug where
  | lidocaine | lidocaine_with_adrenaline | levobupivacaine | ropivacaine
  deriving DecidableEq, Repr

def Drug.id : Drug → String
  | .lidocaine => "lidocaine"
  | .lidocaine_with_adrenaline => "lidocaine_with_adrenaline"
  | .levobupivacaine => "levobupivacaine"
  | .ropivacaine => "ropivacaine"

def Drug.maxMgPerKg : Drug → Rat
  | .lidocaine => 3
  | .lidocaine_with_adrenaline => 7
  | .levobupivacaine => 2
  | .ropivacaine => 3

/-- A strength is a formulary pair. No other pairing can reach the calculation. -/
inductive Strength where
  | l1 | l2 | a1 | a2 | b100 | b125 | b250 | b500 | r200
  deriving DecidableEq, Repr

def formulary : List Strength := [.l1, .l2, .a1, .a2, .b100, .b125, .b250, .b500, .r200]

def Strength.drug : Strength → Drug
  | .l1 | .l2 => .lidocaine
  | .a1 | .a2 => .lidocaine_with_adrenaline
  | .b100 | .b125 | .b250 | .b500 => .levobupivacaine
  | .r200 => .ropivacaine

def Strength.percent : Strength → Rat
  | .l1 | .a1 => 1
  | .l2 | .a2 => 2
  | .b100 => 1/10
  | .b125 => 1/8
  | .b250 => 1/4
  | .b500 => 1/2
  | .r200 => 1/5

structure Dose where
  strength : Strength
  ml : Rat
  deriving DecidableEq, Repr

def mgPerMl (s : Strength) := 10 * s.percent
def doseMg (x : Dose) := x.ml * mgPerMl x.strength
def maxMg (w : Rat) (d : Drug) := w * d.maxMgPerKg
def maxMl (w : Rat) (s : Strength) := maxMg w s.drug / mgPerMl s
def doseFraction (w : Rat) (x : Dose) := doseMg x / maxMg w x.strength.drug
def usedFraction (w : Rat) (ds : List Dose) := Rational.sum (ds.map (doseFraction w))
def remainingFraction (w : Rat) (ds : List Dose) := max (1 - usedFraction w ds) 0
def remainingMl (w : Rat) (ds : List Dose) (s : Strength) :=
  maxMl w s * remainingFraction w ds

inductive LimitStatus where
  | belowLimit | atLimit | exceeded
  deriving DecidableEq, Repr

def limitStatus (w : Rat) (ds : List Dose) : LimitStatus :=
  match compare (usedFraction w ds) 1 with
  | .lt => .belowLimit
  | .eq => .atLimit
  | .gt => .exceeded

def maxDoseReached (w : Rat) (ds : List Dose) := decide (1 ≤ usedFraction w ds)
def maxDoseExceeded (w : Rat) (ds : List Dose) := decide (1 < usedFraction w ds)

structure Calculation where
  used : Rat
  remaining : Rat
  status : LimitStatus
  reached : Bool
  exceeded : Bool
  volumes : List (Strength × Rat × Rat)

def calculate (w : Rat) (ds : List Dose) : Except String Calculation :=
  if minWeightKg ≤ w ∧ w ≤ maxWeightKg then
    if ds.length ≤ maxPriorDoses ∧ ∀ x ∈ ds, 0 < x.ml then
      .ok ⟨usedFraction w ds, remainingFraction w ds, limitStatus w ds,
           maxDoseReached w ds, maxDoseExceeded w ds,
           formulary.map fun s => (s, maxMl w s, remainingMl w ds s)⟩
    else .error "invalid dose history"
  else .error "invalid weight"

end ClinicalCalc.LocalAnaesthetic
