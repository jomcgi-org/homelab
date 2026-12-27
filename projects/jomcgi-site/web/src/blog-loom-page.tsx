import post from "virtual:blog/loom";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostLoomPage() {
  return <BlogPost post={post} />;
}
