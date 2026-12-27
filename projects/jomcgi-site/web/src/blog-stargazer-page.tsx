import post from "virtual:blog/stargazer";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostStargazerPage() {
  return <BlogPost post={post} />;
}
