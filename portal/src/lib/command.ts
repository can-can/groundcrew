/**
 * inFolder tells where a command of the repository works: one with no path works only in
 * the folder of Groundcrew.
 */
export const inFolder = (command: string) => (command.startsWith("sh scripts/") ? ", in the Groundcrew folder" : "");
