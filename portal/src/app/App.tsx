import { useEffect } from "react";
import { session } from "../api/session.ts";
import { message } from "../lib/message.ts";
import { useStore } from "../lib/store.ts";
import { FaultBox } from "./FaultBox.tsx";
import { Portal } from "./Portal.tsx";
import { SignIn } from "./SignIn.tsx";
import { start } from "./start.ts";

export function App() {
  const now = useStore(session);
  useEffect(() => void start(), []);
  return (
    <FaultBox alone>
      {now.status === "in" && <Portal />}
      {now.status === "out" && <SignIn key={now.error} error={now.error} />}
      <Message />
    </FaultBox>
  );
}

const Message = () => {
  const text = useStore(message);
  return (
    <div id="message" role="status" hidden={!text}>
      {text}
    </div>
  );
};
