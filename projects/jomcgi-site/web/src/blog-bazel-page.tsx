import post from "virtual:blog/bazel";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostBazelPage() {
  return <BlogPost post={post} />;
}
