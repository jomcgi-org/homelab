import post from "virtual:blog/clinical-calc-verification";
import { BlogPost } from "./blog-post";
import "virtual:blog/figures.css";
export function PostClinicalCalcVerificationPage() {
  return <BlogPost post={post} />;
}
