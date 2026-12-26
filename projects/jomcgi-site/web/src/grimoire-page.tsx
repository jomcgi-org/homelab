import { Card } from "@astryxdesign/core/Card";
import { Heading } from "@astryxdesign/core/Heading";
import { VStack } from "@astryxdesign/core/Layout";
import { Link } from "@astryxdesign/core/Link";
import { Text } from "@astryxdesign/core/Text";
import { Shell } from "./Shell";
import { grants, lede, links, steps } from "./grimoire-data";
import "./grimoire.css";

export function GrimoirePage() {
  return (
    <Shell current="/grimoire">
      <VStack gap={8}>
        <header className="site-hero">
          <Heading level={1}>Grimoire</Heading>
          <Text type="body" className="commentary">
            {lede}
          </Text>
        </header>
        <nav aria-label="Grimoire">
          <ul className="grimoire-links">
            {links.map((link) => (
              <li key={link.href}>
                <Link
                  href={link.href}
                  type="inherit"
                  color="inherit"
                  hasUnderline
                >
                  {link.label}
                </Link>
              </li>
            ))}
          </ul>
          <p>
            The library is free to browse. The interactive tools sit behind a
            quick human check to keep bots out.
          </p>
        </nav>
        <section aria-labelledby="grimoire-steps">
          <VStack gap={3}>
            <Heading level={2} id="grimoire-steps">
              From scan to query
            </Heading>
            <ol className="grimoire-steps">
              {steps.map((step) => (
                <li key={step.title}>
                  <strong>{step.title}</strong> {step.body}
                </li>
              ))}
            </ol>
          </VStack>
        </section>
        <section aria-labelledby="grimoire-table">
          <VStack gap={3}>
            <Heading level={2} id="grimoire-table">
              At the table
            </Heading>
            <p>
              Each player sees the same creature differently, depending on how
              much their DM has shared. The creature below is made up for this
              demo; real ones work the same way.
            </p>
            <ul className="site-cards">
              {grants.map((grant) => (
                <li key={grant.scope}>
                  <Card>
                    <VStack gap={2}>
                      <Heading level={3}>
                        {grant.scope}: {grant.name}
                      </Heading>
                      {grant.kind && <Text type="body">{grant.kind}</Text>}
                      {grant.stats && <Text type="body">{grant.stats}</Text>}
                      <Text type="body">
                        {grant.opening ? `${grant.opening} ` : ""}
                        {grant.rest}
                      </Text>
                    </VStack>
                  </Card>
                </li>
              ))}
            </ul>
          </VStack>
        </section>
      </VStack>
    </Shell>
  );
}
