import type { Goal, Story } from "../../factory-storyboard/schema/types";

export type Variant = "old" | "mixed" | "fresh";
export declare const VARIANTS: readonly Variant[];
export declare const VARIANT_NOW: string;
export declare function variantParts(variant: Variant): {
  story: Story;
  goal: Goal;
};
export declare function variantFiles(
  variant: Variant,
  change?: (story: Story) => Story,
  changeGoal?: (goal: Goal) => Goal,
): Map<string, string>;
export declare function overviewFiles(
  variant: Variant,
  options?: {
    count?: number;
    second?: boolean;
    narrative?: string[];
    names?: Record<string, string>;
  },
): Map<string, string>;
