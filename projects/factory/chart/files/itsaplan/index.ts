import { startJobEnvMove } from "@repo/db";
import { app } from "./app";
import { startBackgroundJobs } from "./background";
import { factoryRoutes } from "./factory";

import { readerRoutes } from "./factory-reader";

if (process.env.FACTORY_TRACKER_READER === "1") app.use(readerRoutes);
app.use(factoryRoutes).listen(Number(process.env.API_PORT ?? 3000));
startJobEnvMove("api");
startBackgroundJobs();
