@calculator:local_anaesthetic
Feature: Weight-based volumes after earlier doses
  The patient had one or more doses of local anaesthetic in the last 4 hours.
  The effects of different local anaesthetics on the body add up. The
  calculator works out which share of its own maximum each dose used, adds the
  shares, and applies the share that is left to every drug.

  For example, half of the maximum dose of Lidocaine leaves half of the maximum
  dose of Levobupivacaine.

  Scenario: Half of the Lidocaine maximum leaves half of every drug
    10.5 ml of 1% Lidocaine is 105 mg. The maximum for 70 kg is 210 mg.
    Given the patient weighs 70 kg
    And 10.5 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    Then 50.00% of the maximum dose has been used
    And the remaining weight-based volumes are:
      | drug                      | strength | volume   |
      | Lidocaine                 | 1%       | 10.50 ml |
      | Lidocaine                 | 2%       | 5.25 ml  |
      | Lidocaine with Adrenaline | 1%       | 24.50 ml |
      | Lidocaine with Adrenaline | 2%       | 12.25 ml |
      | Levobupivacaine           | 0.1%     | 70.00 ml |
      | Levobupivacaine           | 0.125%   | 56.00 ml |
      | Levobupivacaine           | 0.25%    | 28.00 ml |
      | Levobupivacaine           | 0.5%     | 14.00 ml |
      | Ropivacaine               | 0.2%     | 52.50 ml |
    And the maximum dose has not been reached

  Scenario: Lidocaine 1% and then Levobupivacaine 0.25%
    100 mg of Lidocaine is 10/21 of the maximum and 35 mg of Levobupivacaine is
    1/4 of the maximum. Together they are 61/84, which is about 72.62%.
    Given the patient weighs 70 kg
    And 10 ml of 1% Lidocaine was given in the last 4 hours
    And 14 ml of 0.25% Levobupivacaine was given in the last 4 hours
    When the calculator works out the volumes
    Then exactly 61/84 of the maximum dose has been used
    And 72.62% of the maximum dose has been used
    And the remaining weight-based volumes are:
      | drug                      | strength | volume   |
      | Lidocaine                 | 1%       | 5.75 ml  |
      | Lidocaine                 | 2%       | 2.87 ml  |
      | Lidocaine with Adrenaline | 1%       | 13.41 ml |
      | Lidocaine with Adrenaline | 2%       | 6.70 ml  |
      | Levobupivacaine           | 0.1%     | 38.33 ml |
      | Levobupivacaine           | 0.125%   | 30.66 ml |
      | Levobupivacaine           | 0.25%    | 15.33 ml |
      | Levobupivacaine           | 0.5%     | 7.66 ml  |
      | Ropivacaine               | 0.2%     | 28.75 ml |

  Scenario: Lidocaine with Adrenaline and then Ropivacaine 0.2%
    Each of the two doses is one third of its own maximum, so one third is left.
    Given the patient weighs 60 kg
    And 14 ml of 1% Lidocaine with Adrenaline was given in the last 4 hours
    And 30 ml of 0.2% Ropivacaine was given in the last 4 hours
    When the calculator works out the volumes
    Then exactly 2/3 of the maximum dose has been used
    And the remaining weight-based volumes are:
      | drug                      | strength | volume   |
      | Lidocaine                 | 1%       | 6.00 ml  |
      | Lidocaine                 | 2%       | 3.00 ml  |
      | Lidocaine with Adrenaline | 1%       | 14.00 ml |
      | Lidocaine with Adrenaline | 2%       | 7.00 ml  |
      | Levobupivacaine           | 0.1%     | 40.00 ml |
      | Levobupivacaine           | 0.125%   | 32.00 ml |
      | Levobupivacaine           | 0.25%    | 16.00 ml |
      | Levobupivacaine           | 0.5%     | 8.00 ml  |
      | Ropivacaine               | 0.2%     | 30.00 ml |

  Scenario: Three doses of three different drugs
    Given the patient weighs 70 kg
    And these doses were given in the last 4 hours:
      | drug            | strength | volume |
      | Lidocaine       | 1%       | 5 ml   |
      | Levobupivacaine | 0.25%    | 10 ml  |
      | Ropivacaine     | 0.2%     | 20 ml  |
    When the calculator works out the volumes
    Then exactly 17/28 of the maximum dose has been used
    And the remaining weight-based volume of 1% Lidocaine is 8.25 ml
    And the remaining weight-based volume of 1% Lidocaine with Adrenaline is 19.25 ml
    And the remaining weight-based volume of 0.5% Levobupivacaine is 11.00 ml
    And the remaining weight-based volume of 0.2% Ropivacaine is 41.25 ml

  Scenario: Plain Lidocaine and Lidocaine with Adrenaline in a child
    The two forms of Lidocaine have different maximum doses, so each dose counts
    against its own maximum.
    Given the patient weighs 20 kg
    And 2 ml of 1% Lidocaine was given in the last 4 hours
    And 4 ml of 1% Lidocaine with Adrenaline was given in the last 4 hours
    When the calculator works out the volumes
    Then exactly 13/21 of the maximum dose has been used
    And the remaining weight-based volume of 1% Lidocaine is 2.28 ml
    And the remaining weight-based volume of 0.25% Levobupivacaine is 6.09 ml

  @boundary
  Scenario: Two halves make exactly the maximum
    Half of the Lidocaine maximum and half of the Levobupivacaine maximum are
    together exactly 100%. Nothing is left of any drug.
    Given the patient weighs 70 kg
    And 10.5 ml of 1% Lidocaine was given in the last 4 hours
    And 28 ml of 0.25% Levobupivacaine was given in the last 4 hours
    When the calculator works out the volumes
    Then exactly 1/1 of the maximum dose has been used
    And 100.00% of the maximum dose has been used
    And the maximum dose has been reached exactly
    And every drug at every strength shows 0.00 ml remaining

  Scenario: The order of the doses does not matter
    Given the patient weighs 70 kg
    And these doses were given in the last 4 hours:
      | drug                      | strength | volume |
      | Lidocaine with Adrenaline | 2%       | 5 ml   |
      | Levobupivacaine           | 0.125%   | 20 ml  |
      | Lidocaine                 | 1%       | 3.3 ml |
    When the calculator works out the volumes
    And the same doses are entered in the opposite order
    Then the answer is the same as the first answer

  Scenario: A dose that was entered by mistake is removed
    Given the patient weighs 70 kg
    And 10 ml of 1% Lidocaine was given in the last 4 hours
    When the calculator works out the volumes
    And 14 ml of 0.25% Levobupivacaine is then given
    And the most recent dose is removed
    Then the answer is the same as the first answer
    And exactly 10/21 of the maximum dose has been used

  Scenario: The only dose is removed
    Given the patient weighs 70 kg
    And 30 ml of 1% Lidocaine was given in the last 4 hours
    When the most recent dose is removed
    Then every remaining volume equals the largest weight-based volume
    And 0.00% of the maximum dose has been used
