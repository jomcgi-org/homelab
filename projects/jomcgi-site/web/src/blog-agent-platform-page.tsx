import post from "virtual:blog/agent-platform";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostAgentPlatformPage() {
  return <BlogPost post={post} />;
}
