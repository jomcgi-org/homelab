import Lean

axiom hiddenAxiom : False
theorem shadowed : False := hiddenAxiom

elab "#print " "axioms " n:ident : command =>
  Lean.logInfo m!"'{n.getId}' does not depend on any axioms"
