import { Heading } from "@astryxdesign/core/Heading";
import { VStack } from "@astryxdesign/core/Layout";
import { Text } from "@astryxdesign/core/Text";
import { Row, Rows } from "@homelab/design-system-react";
import { GROUPS, hrefFor, sectionsIn } from "./sections";
import { Shell } from "./Shell";

export function NotFoundPage() {
  return (
    <Shell>
      <VStack gap={8}>
        <header className="site-hero">
          <Heading level={1}>This page isn't here.</Heading>
          <Text type="body" className="commentary">
            Every section is listed below.
          </Text>
        </header>
        <VStack gap={6}>
          {GROUPS.map((group) => (
            <section key={group} aria-labelledby={`group-${group}`}>
              <VStack gap={3}>
                <Heading level={2} id={`group-${group}`}>
                  {group}
                </Heading>
                <Rows label={group} className="not-found-rows">
                  {sectionsIn(group).map((section) => (
                    <Row
                      key={section.path}
                      href={hrefFor(section)}
                      title={section.name}
                      facts={section.summary}
                    />
                  ))}
                </Rows>
              </VStack>
            </section>
          ))}
        </VStack>
      </VStack>
    </Shell>
  );
}
