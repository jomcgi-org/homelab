import post from "virtual:blog/knowledge-graph";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostKnowledgeGraphPage() {
  return <BlogPost post={post} />;
}
