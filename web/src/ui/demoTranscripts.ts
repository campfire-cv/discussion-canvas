// Demo conversations for the replay panel. Each line plays after its delay, and
// is committed exactly as written. (A line with no delay is paced as speech
// instead, and split if it is long — see `parseReplay` on the server.)
export type DemoTranscript = { name: string; script: string }

export const demoTranscripts: DemoTranscript[] = [
  {
    name: 'Dog breeds',
    script: `[+0.5s] A: We should get a dog now that the kids are older.
[+1.0s] B: Yeah, a low-shedding dog breed that fits our small apartment.
[+0.8s] A: Which dog breeds should we compare first?
[+5.0s] B: Those look great. We should also budget for puppy training classes.
[+5.0s] A: Let's check classes later — back to the breeds, let's look closely at the Poodle and French Bulldog.
[+1.0s] B: Can we get more details on the Poodle? I mean the miniature size, not the standard.
[+4.0s] A: Okay, so it barely sheds and it's really smart. What about the French Bulldog's details?
[+4.0s] B: Hmm, Frenchies shed more and they have breathing problems. Can we compare the Poodle and French Bulldog side by side?
[+5.0s] A: The Poodle needs more exercise and grooming, but the Frenchie has more health issues.
[+1.2s] B: Right, and what would each one actually cost us here in Berlin?
[+5.0s] A: Wow, the breeder prices are high for both. Don't forget the Berlin dog tax, the Hundesteuer.
[+1.0s] B: And the dog liability insurance, the Hundehaftpflicht, is mandatory in Berlin too.
[+5.0s] A: So with grooming every six weeks, the Poodle costs more per month, but the Frenchie's vet bills could be bigger.
[+1.0s] B: Let's add up the first-year cost in Berlin for both breeds.
[+6.0s] A: Okay, the Miniature Poodle looks like the better fit for us overall.
[+2.0s] B: Now can we go back to the puppy training classes? What do they cost in Berlin?
[+5.0s] A: Group classes seem fine for a start. Do we need the Hundeführerschein too?
[+5.0s] B: What about adopting from the Tierheim instead of a breeder? Do they ever have poodle mixes?
[+5.0s] A: Add the adoption option to the cost comparison as a third column.
[+5.0s] B: Great. And what do we need to buy before the puppy arrives — crate, bed, leash, that kind of thing?
[+5.0s] A: Let's make that a checklist, sorted by what we need on day one.`,
  },
  {
    name: 'Japan trip',
    script: `[+0.5s] A: So we have seven days in Japan, flying into Tokyo in early April.
[+1.5s] B: Cherry blossom season, right? When does it usually peak in Tokyo versus Kyoto?
[+1.5s] A: I want to split it, maybe four nights Tokyo and three in Kyoto.
[+5.0s] B: How long is the shinkansen from Tokyo to Kyoto, and is the JR pass still worth it?
[+5.0s] A: Let's also look at budget. What does a mid-range hotel cost per night in each city?
[+5.0s] B: Okay, and for Kyoto I really want to see Fushimi Inari and Arashiyama.
[+4.0s] A: Can we see a rough day-by-day plan for the Kyoto part?
[+6.0s] B: Arashiyama in the morning makes sense, the bamboo grove gets packed by ten.
[+4.0s] A: What about a day trip to Nara from Kyoto? How far is it?
[+5.0s] B: Yes, add Nara to the plan, swap it with the second Kyoto temple day.
[+5.0s] A: For Tokyo, I want one day for Shibuya and Harajuku, one for Asakusa and Ueno.
[+4.0s] B: And maybe a day trip to Hakone to see Mount Fuji, if the weather is clear.
[+5.0s] A: Can you put the Tokyo days in a plan too, like the Kyoto one?
[+5.0s] B: Let's total it up — flights from Berlin, hotels, rail, food — for two people.
[+5.0s] A: Hmm, that's more than I thought. Where could we save the most?
[+5.0s] B: Okay, update the budget with a cheaper business hotel in Tokyo.`,
  },
  {
    name: 'Laptop choice',
    script: `[+0.5s] A: I need a new laptop for programming, budget around two thousand dollars.
[+1.5s] B: MacBook Pro 14 or a ThinkPad X1 Carbon? Or the Framework 13?
[+5.0s] A: Battery life matters most to me, then weight.
[+4.0s] B: Compare those three on battery, weight and price.
[+6.0s] A: Actually drop the ThinkPad and add the Dell XPS 14 instead.
[+5.0s] B: And how much RAM do I really need for Docker and a few VMs?
[+5.0s] A: Thirty-two gigs then. Update the comparison with the thirty-two gig configs and their prices.
[+5.0s] B: What about the screens? I stare at code all day, brightness and resolution matter.
[+5.0s] A: Add a screen row to the comparison.
[+5.0s] B: The Framework is repairable though, that counts for something long term.
[+4.0s] A: How do they compare on Linux support? I'd want to dual boot.
[+5.0s] B: Okay, I think it's between the MacBook and the Framework. Highlight those two.
[+5.0s] A: Let's go with the MacBook Pro. When is the next refresh expected, should I wait?`,
  },
]
