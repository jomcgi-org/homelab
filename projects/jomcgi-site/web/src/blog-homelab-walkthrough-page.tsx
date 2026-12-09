import post from "virtual:blog/homelab-walkthrough";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostHomelabWalkthroughPage() {
  return <BlogPost post={post} />;
}
