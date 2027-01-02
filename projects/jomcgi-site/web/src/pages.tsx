import { SlopPage } from "./slop-page";
import { ScotlandSupportPage } from "./scotland-support-page";
import { ScotlandTermsPage } from "./scotland-terms-page";
import { ScotlandPrivacyPage } from "./scotland-privacy-page";
import { ScotlandPage } from "./scotland-page";
import { BlogPage } from "./blog-page";
import { PostClinicalCalcVerificationPage } from "./blog-clinical-calc-verification-page";
import { PostPerfLoopPage } from "./blog-perf-loop-page";
import { PostHomelabWalkthroughPage } from "./blog-homelab-walkthrough-page";
import { PostEmberConformancePage } from "./blog-ember-conformance-page";
import { Post125bOnA4090Page } from "./blog-125b-on-a-4090-page";
import { PostAgentPlatformPage } from "./blog-agent-platform-page";
import { PostBazelPage } from "./blog-bazel-page";
import { PostEmberVMPage } from "./blog-embervm-page";
import { PostKnowledgeGraphPage } from "./blog-knowledge-graph-page";
import { PostLoomPage } from "./blog-loom-page";
import { PostOciModelCachePage } from "./blog-oci-model-cache-page";
import { PostSextantPage } from "./blog-sextant-page";
import { PostShipsPage } from "./blog-ships-page";
import { PostStargazerPage } from "./blog-stargazer-page";
import { PostTripsPage } from "./blog-trips-page";
import { LlmLeaderboardPage } from "./llm-leaderboard-page";
import { HomelabPage } from "./homelab-page";
import { TripsPage } from "./trips-page";
import { TripPage } from "./trip-page";
import { TripDayPage } from "./trip-day-page";
import { TripTimelinePage } from "./trip-timeline-page";
import { StarsPage } from "./stars-page";
import { CvPage } from "./cv-page";
import { HomePage } from "./home-page";
import { HikesPage } from "./hikes-page";
import { NotFoundPage } from "./not-found-page";
import {
  FactoryExperimentsPage,
  FactoryIssuePage,
  FactoryMetricsPage,
  FactoryPage,
  FactoryProjectPage,
  FactoryRunPage,
  FactorySessionPage,
  FactoryWorkPage,
} from "./factory-page";
import { FactoryModelsPage } from "./factory-models-page";
import { GrimoirePage } from "./grimoire-page";
import { GrimoireChatPage } from "./grimoire-chat-page";

/**
 * Every page, keyed by its HTML entry. The pre-render and the tests read this
 * registry; entry scripts never import it, so a route ships only its own page.
 * The accessibility test runs axe on every page listed, so a new page cannot
 * ship without the check.
 */
export const PAGES: Record<string, () => React.JSX.Element> = {
  "factory/index.html": FactoryPage,
  "factory/work.html": FactoryWorkPage,
  "factory/metrics.html": FactoryMetricsPage,
  "factory/experiments.html": FactoryExperimentsPage,
  "factory/experiments/run.html": FactoryRunPage,
  "factory/goals/project.html": FactoryProjectPage,
  "factory/issues/issue.html": FactoryIssuePage,
  "factory/sessions/session.html": FactorySessionPage,
  "factory/models/index.html": FactoryModelsPage,
  "index.html": HomePage,
  "404.html": NotFoundPage,
  "cv.html": CvPage,
  "slop.html": SlopPage,
  "scotland/support.html": ScotlandSupportPage,
  "scotland/terms.html": ScotlandTermsPage,
  "scotland/privacy.html": ScotlandPrivacyPage,
  "scotland.html": ScotlandPage,
  "blog.html": BlogPage,
  "blog/clinical-calc-verification.html": PostClinicalCalcVerificationPage,
  "blog/perf-loop.html": PostPerfLoopPage,
  "blog/homelab-walkthrough.html": PostHomelabWalkthroughPage,
  "blog/ember-conformance.html": PostEmberConformancePage,
  "blog/125b-on-a-4090.html": Post125bOnA4090Page,
  "blog/agent-platform.html": PostAgentPlatformPage,
  "blog/bazel.html": PostBazelPage,
  "blog/embervm.html": PostEmberVMPage,
  "blog/knowledge-graph.html": PostKnowledgeGraphPage,
  "blog/loom.html": PostLoomPage,
  "blog/oci-model-cache.html": PostOciModelCachePage,
  "blog/sextant.html": PostSextantPage,
  "blog/ships.html": PostShipsPage,
  "blog/stargazer.html": PostStargazerPage,
  "blog/trips.html": PostTripsPage,
  "llm-leaderboard.html": LlmLeaderboardPage,
  "homelab.html": HomelabPage,
  "trips.html": TripsPage,
  "trip.html": TripPage,
  "trip-day.html": TripDayPage,
  "trip-timeline.html": TripTimelinePage,
  "hikes.html": HikesPage,
  "stars.html": StarsPage,
  "grimoire.html": GrimoirePage,
  "grimoire/chat.html": GrimoireChatPage,
};
