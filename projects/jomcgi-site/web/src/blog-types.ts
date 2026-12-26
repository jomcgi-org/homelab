export interface PostSummary {
  slug: string;
  title: string;
  summary: string;
  date: string;
  tags: string[];
}
export interface Post extends PostSummary {
  /** The markdown file in the repository. */
  path: string;
  /** The parts of the title with the marker. */
  mark?: string[];
  html: string;
  toc: { depth: number; text: string; id: string }[];
}
